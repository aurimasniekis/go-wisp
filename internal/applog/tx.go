package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// KindMessage is the kind of the chat's rows. The others are inner rows.
const KindMessage = "message"

// Who a row is from.
const (
	FromOperator  = "operator"
	FromAssistant = "assistant"
	FromSystem    = "system"
)

// The states of an operator's row.
const (
	StateQueued = "queued"
	StateTaken  = "taken"
	StateDone   = "done"
	StateFailed = "failed"
)

// How far a voice message's transcript is, and why there is none.
const (
	TranscriptPending = "pending"
	TranscriptDone    = "done"
	TranscriptFailed  = "failed"

	ReasonUnavailable = "unavailable"
	ReasonUnreadable  = "unreadable"
	ReasonEmpty       = "empty"
)

// Row is one entry of the log. Its zero fields are absent.
type Row struct {
	ID   int64
	Rev  int64
	Kind string // KindMessage when empty
	Chat int64
	// At is when it was said: now when zero. The log makes it no later than
	// now and no earlier than the newest row's.
	At       time.Time
	From     string
	Via      string // the channel it was said on, when that isn't the app
	ClientID sql.NullInt64
	ReplyTo  int64
	Group    Group

	Text             string
	Format           string
	File             string
	Transcript       string
	TranscriptReason string
	// Heard is a voice message's whole transcript, when Text has only its
	// beginning. The app isn't shown it.
	Heard    string
	State    string
	Progress string

	Attachment *File // File's record, as rows that are read have it

	// What the app isn't shown.
	StoredAt time.Time // the clock when it was stored, set by the log; At can be ahead of it
	Ref      string    // the Front's message id, or the item the row was made from
	Written  time.Time // the time the Front gets
	Tries    int
	Re       string // a delivery: the Front's id of the message or note it answers
	Turn     string // a delivery: its Front turn, its number there and the row's number in it
	N, Part  int

	// Of an inner row: the brain's job it belongs to, and Inner as JSON.
	Job, Inner string
	ChangedBy  string // a session's: the Stamp of the item that changed it last
}

// Group joins rows that belong together.
type Group struct {
	Key         string
	Index, Size int
}

// Chat is a chat and how far it is read.
type Chat struct {
	ID    int64
	Kind  string
	Title string
	Rev   int64
	ReadState
}

// ReadState is what the operator and the assistant have seen of a chat.
type ReadState struct {
	ReadUpTo  int64
	TakenUpTo int64
	Unread    int // the assistant's messages after ReadUpTo; a group is one
}

// Tx is a transaction that changes one operator's log.
type Tx struct {
	ctx      context.Context
	tx       *store.Tx
	operator string
	now      time.Time
	// before has the read state of each touched chat as it was.
	before map[int64]ReadState
	told   bool // it has an event
	// held and threads are the inner rows and jobs it changes.
	held    map[int64]*held
	threads map[string]*heldThread
}

// Write runs fn in one transaction on the operator's log. fn may run more than
// once, and must not start another write to the database: that would wait for
// this one for ever.
func (l *Log) Write(ctx context.Context, operator string, fn func(*Tx) error) error {
	return l.write(ctx, l.db, "applog.write", operator, fn)
}

func (l *Log) write(ctx context.Context, db *store.DB, name, operator string, fn func(*Tx) error) error {
	if _, err := l.transact(ctx, db, name, operator, fn); err != nil {
		return err
	}
	l.changed(operator)
	return nil
}

// transact is write without waking who waits for a change. It says whether
// there was one that the app is told of.
func (l *Log) transact(ctx context.Context, db *store.DB, name, operator string, fn func(*Tx) error) (told bool, err error) {
	err = db.Tx(ctx, name, func(tx *store.Tx) error {
		told = false
		t := &Tx{ctx: ctx, tx: tx, operator: operator, now: l.now(), before: map[int64]ReadState{},
			held: map[int64]*held{}, threads: map[string]*heldThread{}}
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_operators (operator) VALUES (?) ON CONFLICT DO NOTHING`, operator); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_chats (operator, id, kind) VALUES (?, ?, 'quick') ON CONFLICT DO NOTHING`,
			operator, QuickChat); err != nil {
			return err
		}
		if err := fn(t); err != nil {
			return err
		}
		if err := t.flush(); err != nil {
			return err
		}
		err := t.settle()
		told = t.told
		return err
	})
	if err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return told, nil
}

// Insert adds rows with consecutive ids and one time, and returns them as they
// were stored.
func (t *Tx) Insert(rows ...Row) ([]Row, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	var next, last int64
	if err := t.tx.QueryRowContext(t.ctx, `SELECT next_id, last_at FROM app_operators WHERE operator = ?`, t.operator).
		Scan(&next, &last); err != nil {
		return nil, err
	}
	if next+int64(len(rows))-1 > maxID {
		return nil, ErrFull
	}
	now := t.now.UnixMilli()
	at := now
	if first := rows[0].At; !first.IsZero() {
		at = min(first.UnixMilli(), now)
	}
	at = max(at, last)
	out := slices.Clone(rows)
	for i := range out {
		r := &out[i]
		r.ID, r.At = next+int64(i), fromMillis(at)
		if err := t.put(r); err != nil {
			return nil, err
		}
	}
	_, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET next_id = ?, last_at = ? WHERE operator = ?`,
		next+int64(len(rows)), at, t.operator)
	return out, err
}

// put stores a row under the id and time it was given.
func (t *Tx) put(r *Row) error {
	r.Rev, r.StoredAt = 1, fromMillis(t.now.UnixMilli())
	if r.Kind == "" {
		r.Kind = KindMessage
	}
	typ := eventInner // it changes no read state
	if r.Kind == KindMessage {
		typ = eventMessage
		if err := t.touch(r.Chat); err != nil {
			return err
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_messages (operator, `+rowColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.operator, r.ID, r.Chat, r.Kind, r.Rev, r.At.UnixMilli(), r.StoredAt.UnixMilli(), r.From, r.Via, r.ClientID,
		orNull(r.ReplyTo), r.Text, r.Format, r.Group.Key, r.Group.Index, r.Group.Size, r.File, r.Transcript,
		r.TranscriptReason, r.State, r.Progress, r.Ref, millis(r.Written), r.Tries, r.Re, r.Turn, r.N, r.Part, r.Heard,
		r.Job, r.Inner, r.ChangedBy); err != nil {
		return err
	}
	if err := t.markSent(r.File); err != nil {
		return err
	}
	return t.event(typ, r.ID)
}

// Change lets fn change a row's text, format, file, transcript, state,
// progress, ref, written time and tries, and with a transcript its whole text. The rest of a row is fixed, and
// changes to it are not stored. Ref, written time and tries aren't shown to the
// app: a change of only these raises no rev and gives no event.
func (t *Tx) Change(id int64, fn func(*Row)) error {
	old, err := loadRow(t.ctx, t.tx, t.operator, id)
	if err != nil {
		return err
	}
	r := old
	fn(&r)
	switch {
	case r.shown() != old.shown():
	case r.Ref == old.Ref && r.Written.Equal(old.Written) && r.Tries == old.Tries:
		return nil
	default:
		_, err := t.tx.ExecContext(t.ctx, `UPDATE app_messages SET ref = ?, written = ?, tries = ? WHERE operator = ? AND id = ?`,
			r.Ref, millis(r.Written), r.Tries, t.operator, id)
		return err
	}
	if err := t.touch(old.Chat); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_messages SET rev = rev + 1, text = ?, format = ?, file = ?,
		transcript = ?, transcript_reason = ?, state = ?, progress = ?, ref = ?, written = ?, tries = ?, heard = ?
		WHERE operator = ? AND id = ?`,
		r.Text, r.Format, r.File, r.Transcript, r.TranscriptReason, r.State, r.Progress, r.Ref, millis(r.Written), r.Tries,
		r.Heard, t.operator, id); err != nil {
		return err
	}
	if err := t.markSent(r.File); err != nil {
		return err
	}
	return t.event(eventMessage, id)
}

// shown is what of a row the app sees and Change can change.
func (r Row) shown() [7]string {
	return [7]string{r.Text, r.Format, r.File, r.Transcript, r.TranscriptReason, r.State, r.Progress}
}

// touch notes a chat's read state before the first change in it.
func (t *Tx) touch(chat int64) error {
	if _, ok := t.before[chat]; ok {
		return nil
	}
	c, err := loadChat(t.ctx, t.tx, t.operator, chat)
	if err != nil {
		return err
	}
	t.before[chat] = c.ReadState
	return nil
}

// The first row of a chat that waits for a Front turn, and the newest of the
// operator's rows before it that is after the marker. openQuery repeats the
// condition of app_messages_open, which SQLite can't use without it, and names
// the index: else SQLite takes the whole chat's. takenQuery does the same with
// app_messages_taken, or it would walk back over every row of the assistant.
const (
	openQuery = `SELECT MIN(id) FROM app_messages INDEXED BY app_messages_open
		WHERE operator = ? AND state IN ('queued', 'taken') AND state = 'queued' AND chat = ? AND sender = 'operator'`
	takenQuery = `SELECT MAX(id) FROM app_messages INDEXED BY app_messages_taken
		WHERE operator = ? AND chat = ? AND id > ? AND id < ? AND sender = 'operator'`
)

// take moves the chat's taken_up_to to the highest of the operator's rows
// before which, and at which, none is queued. It never moves it back.
func (t *Tx) take(c *Chat) error {
	var queued, taken sql.NullInt64
	if err := t.tx.QueryRowContext(t.ctx, openQuery, t.operator, c.ID).Scan(&queued); err != nil {
		return err
	}
	if !queued.Valid {
		queued.Int64 = math.MaxInt64
	}
	if err := t.tx.QueryRowContext(t.ctx, takenQuery, t.operator, c.ID, c.TakenUpTo, queued.Int64).Scan(&taken); err != nil {
		return err
	}
	if !taken.Valid {
		return nil
	}
	c.TakenUpTo = taken.Int64
	_, err := t.tx.ExecContext(t.ctx, `UPDATE app_chats SET taken_up_to = ? WHERE operator = ? AND id = ?`,
		c.TakenUpTo, t.operator, c.ID)
	return err
}

// settle tells of every touched chat whose read state is another one now.
func (t *Tx) settle() error {
	for _, id := range slices.Sorted(maps.Keys(t.before)) {
		c, err := loadChat(t.ctx, t.tx, t.operator, id)
		if err != nil {
			return err
		}
		if err := t.take(&c); err != nil {
			return err
		}
		if c.ReadState == t.before[id] {
			continue
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_chats SET rev = rev + 1 WHERE operator = ? AND id = ?`, t.operator, id); err != nil {
			return err
		}
		if err := t.event(eventRead, id); err != nil {
			return err
		}
	}
	return nil
}

// rowColumns are the columns scanRow reads, in its order.
const rowColumns = `id, chat, kind, rev, at, stored_at, sender, via, client_id, reply_to, text, format,
	group_key, group_index, group_size, file, transcript, transcript_reason, state, progress,
	ref, written, tries, re, turn, n, part, heard, job, "inner", changed_by`

func loadRow(ctx context.Context, tx *store.Tx, operator string, id int64) (Row, error) {
	r, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowColumns+` FROM app_messages WHERE operator = ? AND id = ?`, operator, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Row{}, ErrNoRow
	}
	return r, err
}

func scanRow(row interface{ Scan(...any) error }) (Row, error) {
	var r Row
	var at, storedAt int64
	var replyTo, written sql.NullInt64
	err := row.Scan(&r.ID, &r.Chat, &r.Kind, &r.Rev, &at, &storedAt, &r.From, &r.Via, &r.ClientID, &replyTo, &r.Text, &r.Format,
		&r.Group.Key, &r.Group.Index, &r.Group.Size, &r.File, &r.Transcript, &r.TranscriptReason, &r.State, &r.Progress,
		&r.Ref, &written, &r.Tries, &r.Re, &r.Turn, &r.N, &r.Part, &r.Heard, &r.Job, &r.Inner, &r.ChangedBy)
	if err != nil {
		return Row{}, err
	}
	r.At, r.StoredAt, r.ReplyTo = fromMillis(at), fromMillis(storedAt), replyTo.Int64
	if written.Valid {
		r.Written = fromMillis(written.Int64)
	}
	return r, nil
}

// unreadQuery repeats the condition of app_messages_unread and names it, or
// SQLite reads every message after the marker.
const unreadQuery = `SELECT COUNT(*) FILTER (WHERE group_key = '') + COUNT(DISTINCT NULLIF(group_key, ''))
	FROM app_messages INDEXED BY app_messages_unread WHERE operator = ? AND chat = ? AND id > ? AND kind = 'message' AND sender = 'assistant' AND via = ''`

func loadChat(ctx context.Context, tx *store.Tx, operator string, id int64) (Chat, error) {
	c := Chat{ID: id}
	err := tx.QueryRowContext(ctx, `SELECT kind, title, rev, read_up_to, taken_up_to FROM app_chats WHERE operator = ? AND id = ?`,
		operator, id).Scan(&c.Kind, &c.Title, &c.Rev, &c.ReadUpTo, &c.TakenUpTo)
	if errors.Is(err, sql.ErrNoRows) {
		return Chat{}, ErrNoChat
	}
	if err != nil {
		return Chat{}, err
	}
	err = tx.QueryRowContext(ctx, unreadQuery, operator, id, c.ReadUpTo).Scan(&c.Unread)
	return c, err
}

func orNull(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }
