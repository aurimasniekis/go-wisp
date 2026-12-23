package applog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// The types of stored events.
const (
	eventMessage = "message"
	eventRead    = "read"
	eventRemoved = "removed"
	// eventInner is a message event of an inner row.
	eventInner = "inner"
)

// Cursor is a position in an operator's events: the event's number and its
// nonce. Others treat it as opaque.
type Cursor string

// Start is the cursor of an empty log.
const Start Cursor = "0-0"

func cursor(seq int64, nonce string) Cursor {
	return Cursor(strconv.FormatInt(seq, 10) + "-" + nonce)
}

// wellFormed is how a cursor the log gave looks.
var wellFormed = regexp.MustCompile(`^(0-0|[1-9][0-9]{0,18}-[0-9a-z]{8})$`)

// WellFormed reports whether c looks like a cursor the log gives. One that
// doesn't is unknown, whatever number it begins with.
func (c Cursor) WellFormed() bool { return wellFormed.MatchString(string(c)) }

// Event is one change. It shows what changed as it is when the event is read,
// so a later change can already be in it. Exactly one of Message, Read and
// UpTo is set.
type Event struct {
	Cursor  Cursor
	Type    string
	At      time.Time // the clock when it was stored
	Message *Row      // a row, new or changed
	Read    *Chat     // a chat with a new read state
	UpTo    int64     // the rows up to this id are gone
}

// Page is a part of an operator's events.
type Page struct {
	Events []Event
	// Next is where to go on. It can be past the last event: those about rows
	// that are gone are left out.
	Next Cursor
	// More says that there were further events when this was read.
	More bool
}

// event stores an event. ref is what changed: a row, a chat, or up to which
// row all are gone.
func (t *Tx) event(typ string, ref int64) error {
	t.told = true
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_events (operator, nonce, at, type, ref) VALUES (?, ?, ?, ?, ?)`,
		t.operator, strings.ToLower(rand.Text()[:8]), t.now.UnixMilli(), typ, ref)
	return err
}

// Cursor returns the position after the operator's newest event.
func (l *Log) Cursor(ctx context.Context, operator string) (c Cursor, err error) {
	err = l.db.ReadTx(ctx, "applog.cursor", func(tx *store.Tx) error {
		c, err = newest(ctx, tx, operator)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("applog: %w", err)
	}
	return c, nil
}

func newest(ctx context.Context, tx *store.Tx, operator string) (Cursor, error) {
	var seq int64
	var nonce string
	err := tx.QueryRowContext(ctx, `SELECT seq, nonce FROM app_events WHERE operator = ? ORDER BY seq DESC LIMIT 1`, operator).
		Scan(&seq, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return Start, nil
	}
	return cursor(seq, nonce), err
}

// After returns the operator's events after a cursor, at most limit (at least
// 1) of them, without those of inner rows: Page.Next is past them. The error is
// ErrCursorExpired or ErrCursorUnknown when the cursor can't be resumed.
func (l *Log) After(ctx context.Context, operator string, c Cursor, limit int) (Page, error) {
	return l.after(ctx, operator, c, limit, false)
}

// AllAfter is After with the events of inner rows. Of several about one inner
// row it has only the last.
func (l *Log) AllAfter(ctx context.Context, operator string, c Cursor, limit int) (Page, error) {
	return l.after(ctx, operator, c, limit, true)
}

func (l *Log) after(ctx context.Context, operator string, c Cursor, limit int, inner bool) (Page, error) {
	var p Page
	err := l.db.ReadTx(ctx, "applog.after", func(tx *store.Tx) error {
		seq, err := resume(ctx, tx, operator, c)
		if err != nil {
			return err
		}
		p, err = read(ctx, tx, operator, c, seq, max(1, limit), inner)
		return err
	})
	if err != nil {
		return Page{}, fmt.Errorf("applog: %w", err)
	}
	return p, nil
}

// resume checks a cursor and returns its number.
func resume(ctx context.Context, tx *store.Tx, operator string, c Cursor) (int64, error) {
	var pruned int64
	err := tx.QueryRowContext(ctx, `SELECT pruned_to FROM app_operators WHERE operator = ?`, operator).Scan(&pruned)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if c == Start {
		if pruned > 0 {
			return 0, ErrCursorExpired
		}
		return 0, nil
	}
	number, nonce, _ := strings.Cut(string(c), "-")
	seq, err := strconv.ParseInt(number, 10, 64)
	if err != nil || seq < 1 || cursor(seq, nonce) != c {
		return 0, ErrCursorUnknown
	}
	var owner, kept string
	err = tx.QueryRowContext(ctx, `SELECT operator, nonce FROM app_events WHERE seq = ?`, seq).Scan(&owner, &kept)
	switch {
	case errors.Is(err, sql.ErrNoRows) && seq <= pruned:
		return 0, ErrCursorExpired
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrCursorUnknown
	case err != nil:
		return 0, err
	case owner != operator || kept != nonce:
		return 0, ErrCursorUnknown
	}
	return seq, nil
}

// talkEventsQuery repeats the condition of app_events_talk.
const (
	allEventsQuery  = `SELECT seq, nonce, at, type, ref FROM app_events WHERE operator = ? AND seq > ? ORDER BY seq LIMIT ?`
	talkEventsQuery = `SELECT seq, nonce, at, type, ref FROM app_events INDEXED BY app_events_talk
		WHERE operator = ? AND seq > ? AND type <> 'inner' ORDER BY seq LIMIT ?`
)

func read(ctx context.Context, tx *store.Tx, operator string, from Cursor, seq int64, limit int, inner bool) (Page, error) {
	type stored struct {
		Event
		ref int64
	}
	query := talkEventsQuery
	if inner {
		query = allEventsQuery
	}
	rows, err := tx.QueryContext(ctx, query, operator, seq, limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	var all []stored
	for rows.Next() {
		var e stored
		var at int64
		var nonce string
		if err := rows.Scan(&seq, &nonce, &at, &e.Type, &e.ref); err != nil {
			return Page{}, err
		}
		e.Cursor, e.At = cursor(seq, nonce), fromMillis(at)
		all = append(all, e)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	p := Page{Next: from}
	if len(all) > limit {
		all, p.More = all[:limit], true
	}
	last := map[int64]Cursor{} // of each inner row
	for _, e := range all {
		if e.Type == eventInner {
			last[e.ref] = e.Cursor
		}
	}
	for _, e := range all {
		p.Next = e.Cursor
		switch e.Type {
		case eventMessage, eventInner:
			if e.Type == eventInner {
				if last[e.ref] != e.Cursor {
					continue
				}
				e.Type = eventMessage
			}
			r, err := loadRow(ctx, tx, operator, e.ref)
			if errors.Is(err, ErrNoRow) {
				continue // a removed event tells of it
			}
			if err != nil {
				return Page{}, err
			}
			if err := withFiles(ctx, tx, operator, &r); err != nil {
				return Page{}, err
			}
			e.Message = &r
		case eventRead:
			c, err := loadChat(ctx, tx, operator, e.ref)
			if err != nil {
				return Page{}, err
			}
			e.Read = &c
		case eventRemoved:
			e.UpTo = e.ref
		default:
			continue // a later version's, after a downgrade
		}
		p.Events = append(p.Events, e.Event)
	}
	if !inner && !p.More {
		// Past the inner rows' events too.
		p.Next, err = newest(ctx, tx, operator)
	}
	return p, err
}

// PruneEvents deletes events that are over 30 days old, beyond an operator's
// newest 100,000 of the chat or beyond the newest 400,000 of all, oldest first
// and never an operator's newest. It does so in short transactions, since other
// writes wait for each.
func (l *Log) PruneEvents(ctx context.Context) error {
	operators, err := l.operators(ctx)
	if err != nil {
		return fmt.Errorf("applog: prune: %w", err)
	}
	for _, operator := range operators {
		if err := l.pruneEvents(ctx, operator); err != nil {
			return fmt.Errorf("applog: prune: %w", err)
		}
	}
	return nil
}

func (l *Log) operators(ctx context.Context) ([]string, error) {
	rows, err := l.db.Read().QueryContext(ctx, `SELECT operator FROM app_operators ORDER BY operator`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var operator string
		if err := rows.Scan(&operator); err != nil {
			return nil, err
		}
		out = append(out, operator)
	}
	return out, rows.Err()
}

func (l *Log) pruneEvents(ctx context.Context, operator string) error {
	// Events are only ever added after the first one to keep, so it can be
	// looked up outside the transactions that delete. Deleting stops at the
	// first young event, also when an older one follows it (the clock was set
	// back): a gap would be missed by a phone that resumes.
	var first sql.NullInt64
	if err := l.db.Read().QueryRowContext(ctx, `SELECT MAX(
			COALESCE((SELECT seq FROM app_events WHERE operator = ?1 AND at >= ?2 ORDER BY seq LIMIT 1), newest),
			COALESCE((SELECT seq FROM app_events WHERE operator = ?1 AND type <> 'inner' ORDER BY seq DESC LIMIT 1 OFFSET ?3), 0),
			COALESCE((SELECT seq FROM app_events WHERE operator = ?1 ORDER BY seq DESC LIMIT 1 OFFSET ?4), 0))
		FROM (SELECT MAX(seq) AS newest FROM app_events WHERE operator = ?1)`,
		operator, l.now().Add(-l.keep).UnixMilli(), l.most-1, l.all-1).Scan(&first); err != nil {
		return err
	}
	for more := first.Valid; more; {
		if err := l.db.Tx(ctx, "applog.prune", func(tx *store.Tx) error {
			var upTo sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM (SELECT seq FROM app_events WHERE operator = ? AND seq < ? ORDER BY seq LIMIT ?)`,
				operator, first.Int64, l.batch).Scan(&upTo); err != nil {
				return err
			}
			if more = upTo.Valid; !more {
				return nil
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM app_events WHERE operator = ? AND seq <= ?`, operator, upTo.Int64); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE app_operators SET pruned_to = ? WHERE operator = ?`, upTo.Int64, operator)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
