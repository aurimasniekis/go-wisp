package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Topics (docs/ios-app.md, "Topics"). A row has two places: Row.Chat, where it
// was said, never changes; Row.Topic is the topic it belongs to, and is set once
// its talk has ended. The Quick Chat shows the rows with its chat, a topic
// those with its topic.

// The kinds of chats.
const (
	ChatQuick = "quick"
	ChatTopic = "topic"
)

// Who named a topic.
const (
	NamedByOperator = "operator"
	NamedByServer   = "server"
)

// The limits of topics. At the first one the topic that was left alone for
// longest is archived; at the second no new one is made.
const (
	MaxTopics    = 500  // not archived
	MaxTopicsAll = 5000 // with the archived ones
	TitleChars   = 80
)

// smallTitle is the title of the topic for small things.
const smallTitle = "Small things"

// eventChat is of a topic: made, changed or deleted.
const eventChat = "chat"

// eventGone is a message event whose row was deleted with its topic. It isn't
// stored: who asks for topics gets it in the message event's place.
const eventGone = "gone"

// dropped deliveries are kept this long. A start looks back a day; the rest is
// for a clock that was changed.
const droppedFor = 7 * 24 * time.Hour

var (
	// ErrTooManyTopics says that the operator has MaxTopicsAll of them.
	ErrTooManyTopics = errors.New("applog: too many topics")
	// ErrChatBusy says that a message in the topic isn't finished, or a question
	// in the talk isn't answered.
	ErrChatBusy = errors.New("applog: a message or a question in it is open")
	// ErrNotTopic says that the chat is the Quick Chat.
	ErrNotTopic = errors.New("applog: not a topic")
	// ErrNotSmall says that a row is in no talk among the small things.
	ErrNotSmall = errors.New("applog: the row is in no talk of the small things")
	// ErrGroupChat says that a row names another chat than its group's others.
	ErrGroupChat = errors.New("applog: the group is in another chat")
	// ErrTalkState says that a talk isn't in the state for this, or is gone.
	ErrTalkState = errors.New("applog: the talk isn't in that state")
)

// Topic is what a topic has besides its read state.
type Topic struct {
	Rev       int64
	Title     string // empty while it has none
	NamedBy   string
	Small     bool // the one for small things
	Archived  bool
	Deleted   bool
	CreatedAt time.Time

	told int64 // the seq of its first event
}

// Want is what a reader of the log asked for besides the Quick Chat's messages.
type Want struct {
	Inner  bool // inner rows
	Topics bool // topics, and the rows written in them
}

// The states of a talk.
const (
	TalkOpen   = "open"
	TalkEnded  = "ended"
	TalkSorted = "sorted"
)

// Talk is one stretch of talk in the Quick Chat.
type Talk struct {
	ID      int64 // the first id its rows could have
	State   string
	EndedAt time.Time
	Topic   int64 // once sorted
}

// Sorting is where an ended talk goes, and why.
type Sorting struct {
	Keep  bool   // a topic of its own, else the small things
	Title string // of the topic, or for one it may get later
	Why   string
	Model string
	Cost  float64 // US dollars
}

// BeginTalks has the operator's messages from now on be parts of talks, unless
// they are already: somebody asked for topics.
func (l *Log) BeginTalks(ctx context.Context, operator string) error {
	var from int64
	err := l.db.Read().QueryRowContext(ctx, `SELECT talks_from FROM app_operators WHERE operator = ?`, operator).Scan(&from)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("applog: %w", err)
	}
	if from != 0 {
		return nil
	}
	_, err = l.transact(ctx, l.db, "applog.talks", operator, func(t *Tx) error {
		_, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET talks_from = next_id WHERE operator = ? AND talks_from = 0`, t.operator)
		return err
	})
	return err
}

// lastID is the newest id that was given to a row.
func (t *Tx) lastID() (id int64, err error) {
	err = t.tx.QueryRowContext(t.ctx, `SELECT next_id - 1 FROM app_operators WHERE operator = ?`, t.operator).Scan(&id)
	return id, err
}

// joinTalk returns the open talk for the operator's own message in the Quick
// Chat, begun with it when there is none; 0 before talks begin (BeginTalks).
func (t *Tx) joinTalk() (int64, error) {
	var from, next int64
	if err := t.tx.QueryRowContext(t.ctx, `SELECT talks_from, next_id FROM app_operators WHERE operator = ?`, t.operator).
		Scan(&from, &next); err != nil || from == 0 {
		return 0, err
	}
	talk, err := t.OpenTalk()
	if !errors.Is(err, ErrNoRow) {
		return talk.ID, err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO app_talks (operator, id, state) VALUES (?, ?, 'open')`, t.operator, next)
	return next, err
}

const talkColumns = `id, state, ended_at, topic`

func scanTalk(row *sql.Row) (k Talk, err error) {
	var ended sql.NullInt64
	if err := row.Scan(&k.ID, &k.State, &ended, &k.Topic); err != nil {
		return Talk{}, noRow(err)
	}
	if ended.Valid {
		k.EndedAt = fromMillis(ended.Int64)
	}
	return k, nil
}

// OpenTalk returns the running talk; ErrNoRow when there is none.
func (t *Tx) OpenTalk() (Talk, error) {
	return scanTalk(t.tx.QueryRowContext(t.ctx, `SELECT `+talkColumns+` FROM app_talks WHERE operator = ? AND state = 'open'`, t.operator))
}

// Talk returns a talk; ErrNoRow when it is gone.
func (t *Tx) Talk(id int64) (Talk, error) {
	return scanTalk(t.tx.QueryRowContext(t.ctx, `SELECT `+talkColumns+` FROM app_talks WHERE operator = ? AND id = ?`, t.operator, id))
}

// EndTalk ends the running talk: the next message begins another. Its rows stay
// without a topic until SortTalk.
func (t *Tx) EndTalk(id int64) error {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE app_talks SET state = 'ended', ended_at = ? WHERE operator = ? AND id = ? AND state = 'open'`,
		t.now.UnixMilli(), t.operator, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrTalkState)
	}
	return nil
}

// SortTalk gives an ended talk its topic, once, and returns that: one of its
// own, or the small things, which take it too when there is no room for
// another topic. A talk without rows any more is forgotten and has none.
func (t *Tx) SortTalk(id int64, s Sorting) (topic int64, err error) {
	k, err := t.Talk(id)
	if errors.Is(err, ErrNoRow) || err == nil && k.State != TalkEnded {
		return 0, ErrTalkState
	}
	if err != nil {
		return 0, err
	}
	var any bool
	if err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM app_messages WHERE operator = ? AND talk = ? AND talk <> 0)`,
		t.operator, id).Scan(&any); err != nil {
		return 0, err
	}
	if !any {
		_, err := t.tx.ExecContext(t.ctx, `DELETE FROM app_talks WHERE operator = ? AND id = ?`, t.operator, id)
		return 0, err
	}
	if s.Keep {
		topic, err = t.newTopic(newTopic{title: s.Title, namedBy: NamedByServer})
	}
	if errors.Is(err, ErrTooManyTopics) {
		// What is stored says where the talk went, not what the model wanted.
		s.Keep, s.Why = false, strings.TrimSpace("No room for another topic. "+s.Why)
	}
	if !s.Keep {
		topic, err = t.smallThings()
	}
	if err != nil {
		return 0, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_talks SET state = 'sorted', topic = ?, title = ?, keep = ?, why = ?, model = ?, cost = cost + ?
		WHERE operator = ? AND id = ?`, topic, s.Title, s.Keep, s.Why, s.Model, s.Cost, t.operator, id); err != nil {
		return 0, err
	}
	return topic, t.moveTalk(id, topic)
}

const talkRowsQuery = `SELECT id, kind FROM app_messages INDEXED BY app_messages_of_talk WHERE operator = ? AND talk = ? AND talk <> 0 ORDER BY id`

// moveTalk gives a talk's rows their topic and tells of each. The topic was told
// of before.
func (t *Tx) moveTalk(talk, topic int64) error {
	for _, chat := range []int64{QuickChat, topic} {
		if err := t.touch(chat); err != nil {
			return err
		}
	}
	type row struct {
		id   int64
		kind string
	}
	load := func() (out []row, err error) {
		rows, err := t.tx.QueryContext(t.ctx, talkRowsQuery, t.operator, talk)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.kind); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	rows, err := load()
	if err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_messages SET topic = ?, rev = rev + 1 WHERE operator = ? AND talk = ? AND talk <> 0`,
		topic, t.operator, talk); err != nil {
		return err
	}
	for _, r := range rows {
		typ := eventMessage
		if r.kind != KindMessage {
			typ = eventInner
		}
		if err := t.event(typ, r.id); err != nil {
			return err
		}
	}
	return nil
}

type newTopic struct {
	clientID       sql.NullInt64
	title, namedBy string
	small          bool
}

// newTopic makes a topic and tells of it.
func (t *Tx) newTopic(n newTopic) (id int64, err error) {
	var all int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM app_chats WHERE operator = ? AND id <> ? AND deleted_at IS NULL`,
		t.operator, QuickChat).Scan(&all); err != nil {
		return 0, err
	}
	// The small things must have a place, whatever the number.
	if all >= t.topicsAll && !n.small {
		return 0, ErrTooManyTopics
	}
	var next int64
	if err := t.tx.QueryRowContext(t.ctx, `SELECT next_chat, next_id FROM app_operators WHERE operator = ?`, t.operator).
		Scan(&id, &next); err != nil {
		return 0, err
	}
	if id > maxID {
		return 0, ErrTooManyTopics
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET next_chat = ? WHERE operator = ?`, id+1, t.operator); err != nil {
		return 0, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_chats (operator, id, kind, title, client_id, named_by, topic_rev, small, created_at, touched)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		t.operator, id, ChatTopic, n.title, n.clientID, n.namedBy, n.small, t.now.UnixMilli(), next-1); err != nil {
		return 0, err
	}
	if err := t.event(eventChat, id); err != nil {
		return 0, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_chats SET told = ? WHERE operator = ? AND id = ?`, t.seq, t.operator, id); err != nil {
		return 0, err
	}
	return id, t.makeRoom(id)
}

func (t *Tx) smallThings() (id int64, err error) {
	err = t.tx.QueryRowContext(t.ctx, `SELECT id FROM app_chats WHERE operator = ? AND small = 1 AND deleted_at IS NULL`, t.operator).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return t.newTopic(newTopic{title: smallTitle, namedBy: NamedByServer, small: true})
	}
	return id, err
}

// oldestTopicQuery is the topic that was left alone for longest: neither made,
// brought back nor given a message since.
const oldestTopicQuery = `SELECT c.id FROM app_chats c
	WHERE c.operator = ? AND c.id NOT IN (1, ?) AND c.deleted_at IS NULL AND c.archived_at IS NULL
	ORDER BY MAX(c.touched, COALESCE((SELECT MAX(m.id) FROM app_messages m INDEXED BY app_messages_topic_talk
		WHERE m.operator = c.operator AND m.topic = c.id AND m.topic <> 0 AND m.kind = 'message'), 0)), c.id LIMIT 1`

// makeRoom archives topics until no more are in the list than may be, the one
// that was left alone for longest first, but never but.
func (t *Tx) makeRoom(but int64) error {
	var n int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM app_chats WHERE operator = ? AND id <> ? AND deleted_at IS NULL AND archived_at IS NULL`,
		t.operator, QuickChat).Scan(&n); err != nil {
		return err
	}
	for ; n > t.topics; n-- {
		var id int64
		if err := t.tx.QueryRowContext(t.ctx, oldestTopicQuery, t.operator, but).Scan(&id); err != nil {
			return err
		}
		if err := t.setTopic(id, `archived_at = ?`, t.now.UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

// setTopic changes a topic and tells of it.
func (t *Tx) setTopic(id int64, set string, args ...any) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_chats SET topic_rev = topic_rev + 1, `+set+` WHERE operator = ? AND id = ?`,
		append(args, t.operator, id)...); err != nil {
		return err
	}
	return t.event(eventChat, id)
}

// back brings an archived topic back.
func (t *Tx) back(id int64) error {
	last, err := t.lastID()
	if err != nil {
		return err
	}
	if err := t.setTopic(id, `archived_at = NULL, touched = ?`, last); err != nil {
		return err
	}
	return t.makeRoom(id)
}

// place sets a new row's topic: its chat, when that is one, or that of its talk.
// A message brings an archived topic back, told of before the row is.
func (t *Tx) place(r *Row) error {
	r.Topic = 0
	if r.Chat != QuickChat {
		r.Talk, r.Topic = 0, r.Chat
	} else if r.Talk != 0 {
		k, err := t.Talk(r.Talk)
		if errors.Is(err, ErrNoRow) {
			r.Talk = 0 // deleted with its topic
		} else if err != nil {
			return err
		}
		r.Topic = k.Topic
	}
	if r.Topic == 0 {
		return nil
	}
	c, err := loadChat(t.ctx, t.tx, t.operator, r.Topic)
	if err != nil {
		return err
	}
	if c.Topic.Archived && r.Kind == KindMessage {
		return t.back(r.Topic)
	}
	return nil
}

// touchRow is touch for both places of a row.
func (t *Tx) touchRow(chat, topic int64) error {
	if err := t.touch(chat); err != nil || topic == 0 {
		return err
	}
	return t.touch(topic)
}

// CreateTopic makes a topic for the app, whose number for it is clientID: a
// repeat makes nothing and returns the topic as it is. With a row, it takes
// over the talk of that row, which is among the small things; without a title
// it then gets the one the talk was sorted with.
//
// asks says whether one of the notes, which the talk has answers to, is an open
// question: it was shown among the small things, and can't be moved from there
// (ErrChatBusy). It runs in the transaction, so it must not write.
func (l *Log) CreateTopic(ctx context.Context, operator string, clientID int64, title string, row int64,
	asks func(ctx context.Context, notes []string) (bool, error)) (c Chat, repeat bool, err error) {
	var id int64
	err = l.write(ctx, l.accept, "applog.topic", operator, func(t *Tx) error {
		repeat = false
		var deleted bool
		err := t.tx.QueryRowContext(ctx, `SELECT id, deleted_at IS NOT NULL FROM app_chats WHERE operator = ? AND client_id = ? AND client_id IS NOT NULL`,
			operator, clientID).Scan(&id, &deleted)
		switch {
		case err == nil && deleted:
			return ErrNoChat
		case err == nil:
			repeat = true
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		n := newTopic{clientID: sql.NullInt64{Int64: clientID, Valid: true}, title: title, namedBy: NamedByOperator}
		if title == "" {
			n.namedBy = NamedByServer
		}
		if row == 0 {
			if id, err = t.newTopic(n); err != nil || title != "" {
				return err
			}
			// The model names it after its first answer.
			_, err = t.tx.ExecContext(ctx, `UPDATE app_chats SET naming = 0 WHERE operator = ? AND id = ?`, operator, id)
			return err
		}
		talk, small, err := t.smallTalk(row)
		if err != nil {
			return err
		}
		notes, err := t.TalkNotes(talk)
		if err != nil {
			return err
		}
		if len(notes) > 0 {
			if open, err := asks(ctx, notes); err != nil {
				return err
			} else if open {
				return ErrChatBusy
			}
		}
		if title == "" {
			if err := t.tx.QueryRowContext(ctx, `SELECT title FROM app_talks WHERE operator = ? AND id = ?`, operator, talk).Scan(&n.title); err != nil {
				return err
			}
		}
		if id, err = t.newTopic(n); err != nil {
			return err
		}
		if err := t.touch(small); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE app_talks SET topic = ? WHERE operator = ? AND id = ?`, id, operator, talk); err != nil {
			return err
		}
		if err := t.moveTalk(talk, id); err != nil {
			return err
		}
		// What was read among the small things stays read.
		_, err = t.tx.ExecContext(ctx, `UPDATE app_chats SET read_up_to = MIN(
				(SELECT s.read_up_to FROM app_chats s WHERE s.operator = ?1 AND s.id = ?2),
				(SELECT MAX(id) FROM app_messages WHERE operator = ?1 AND topic = ?3 AND topic <> 0))
			WHERE operator = ?1 AND id = ?3`, operator, small, id)
		return err
	})
	if err != nil {
		return Chat{}, false, err
	}
	c, err = l.chatNow(ctx, operator, id)
	return c, repeat, err
}

// smallTalk returns the talk of a row among the small things, and their topic.
func (t *Tx) smallTalk(row int64) (talk, small int64, err error) {
	r, err := t.Row(row)
	if errors.Is(err, ErrNoRow) || err == nil && (r.Talk == 0 || r.Topic == 0) {
		return 0, 0, ErrNotSmall
	}
	if err != nil {
		return 0, 0, err
	}
	c, err := loadChat(t.ctx, t.tx, t.operator, r.Topic)
	if err == nil && !c.Topic.Small {
		err = ErrNotSmall
	}
	return r.Talk, r.Topic, err
}

// chatNow returns a chat as it is.
func (l *Log) chatNow(ctx context.Context, operator string, id int64) (c Chat, err error) {
	err = l.db.ReadTx(ctx, "applog.chat", func(tx *store.Tx) error {
		c, err = loadChat(ctx, tx, operator, id)
		return err
	})
	if err != nil {
		return Chat{}, fmt.Errorf("applog: %w", err)
	}
	return c, nil
}

// ChangeTopic renames a topic, archives it or brings it back; nil leaves
// something as it is. A change of nothing tells nobody.
func (l *Log) ChangeTopic(ctx context.Context, operator string, id int64, title *string, archived *bool) (Chat, error) {
	if id == QuickChat {
		return Chat{}, ErrNotTopic
	}
	err := l.write(ctx, l.accept, "applog.topic", operator, func(t *Tx) error {
		c, err := loadChat(ctx, t.tx, operator, id)
		if err != nil {
			return err
		}
		// One event for both. A name the operator confirms is theirs.
		rename := title != nil && (*title != c.Topic.Title || c.Topic.NamedBy != NamedByOperator)
		move := archived != nil && *archived != c.Topic.Archived
		if !rename && !move {
			return nil
		}
		set, args := "", []any{}
		if rename {
			set, args = `title = ?, named_by = ?, naming = NULL`, append(args, *title, NamedByOperator)
		}
		if move {
			if rename {
				set += ", "
			}
			var at sql.NullInt64
			if *archived {
				at = millis(t.now)
			}
			last, err := t.lastID()
			if err != nil {
				return err
			}
			set, args = set+`archived_at = ?, touched = ?`, append(args, at, last)
		}
		if err := t.setTopic(id, set, args...); err != nil {
			return err
		}
		return t.makeRoom(id)
	})
	if err != nil {
		return Chat{}, err
	}
	return l.chatNow(ctx, operator, id)
}

// busyQuery repeats the condition of app_messages_open.
const busyQuery = `SELECT EXISTS (SELECT 1 FROM app_messages INDEXED BY app_messages_open
	WHERE operator = ? AND state IN ('queued', 'taken') AND topic = ?)`

// dropQuery notes the deliveries and the inner rows (droppedInner) of a topic. It
// names the index, or SQLite walks all of the operator's deliveries.
const dropQuery = `INSERT INTO app_dropped (operator, turn, n, at)
	SELECT DISTINCT operator, CASE kind WHEN 'message' THEN turn ELSE kind || ':' || ref END, n, ? FROM app_messages INDEXED BY app_messages_topic
	WHERE operator = ? AND topic = ? AND topic <> 0 AND (turn <> '' OR kind <> 'message' AND ref <> '') ON CONFLICT DO NOTHING`

// DeleteTopic deletes a topic for good, and its rows from both of their places
// at once. Purge then removes them. Deleting it again changes nothing.
func (l *Log) DeleteTopic(ctx context.Context, operator string, id int64) error {
	if id == QuickChat {
		return ErrNotTopic
	}
	return l.write(ctx, l.accept, "applog.delete", operator, func(t *Tx) error {
		var deleted, busy bool
		err := t.tx.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM app_chats WHERE operator = ? AND id = ?`, operator, id).Scan(&deleted)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoChat
		}
		if err != nil || deleted {
			return err
		}
		if err := t.tx.QueryRowContext(ctx, busyQuery, operator, id).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return ErrChatBusy
		}
		if err := t.touch(QuickChat); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(ctx, dropQuery, t.now.UnixMilli(), operator, id); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE app_messages SET chat = 0, topic = 0, talk = 0 WHERE operator = ? AND topic = ? AND topic <> 0`,
			operator, id); err != nil {
			return err
		}
		return t.endTopic(id)
	})
}

// endTopic marks a topic without rows deleted, forgets what was said of it and
// tells of it. Jobs asked in it answer in the Quick Chat from now on.
func (t *Tx) endTopic(id int64) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_jobs SET chat = ?1, talk = 0 WHERE operator = ?2 AND
		(chat = ?3 OR talk IN (SELECT id FROM app_talks WHERE operator = ?2 AND topic = ?3))`, QuickChat, t.operator, id); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM app_talks WHERE operator = ? AND topic = ?`, t.operator, id); err != nil {
		return err
	}
	return t.setTopic(id, `deleted_at = ?, title = ''`, t.now.UnixMilli())
}

// Purge removes the rows of deleted topics, in batches, and returns what each
// operator lost. After an error, what it returns was removed all the same; the
// next call goes on.
func (l *Log) Purge(ctx context.Context) ([]Removed, error) {
	operators, err := l.operators(ctx)
	if err != nil {
		return nil, fmt.Errorf("applog: purge: %w", err)
	}
	if _, err := l.db.Write().ExecContext(ctx, `DELETE FROM app_dropped WHERE at < ?`, l.now().Add(-droppedFor).UnixMilli()); err != nil {
		return nil, fmt.Errorf("applog: purge: %w", err)
	}
	var out []Removed
	for _, operator := range operators {
		r, err := l.PurgeOf(ctx, operator)
		if r.Rows > 0 {
			out = append(out, r)
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// PurgeOf is Purge for one operator.
func (l *Log) PurgeOf(ctx context.Context, operator string) (Removed, error) {
	r := Removed{Operator: operator}
	for {
		var any bool
		if err := l.db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_messages WHERE operator = ? AND chat = 0)`, operator).Scan(&any); err != nil {
			return r, fmt.Errorf("applog: purge: %w", err)
		}
		if !any {
			return r, nil
		}
		var rows int
		var files []string
		if _, err := l.transact(ctx, l.db, "applog.purge", operator, func(t *Tx) error {
			batch, err := t.oldRows(`chat = 0`, maxID, l.purge)
			if err != nil || len(batch) == 0 {
				return err
			}
			rows = len(batch)
			files, err = t.erase(batch, `chat = 0`)
			return err
		}); err != nil {
			return r, err
		}
		r.Rows, r.Files = r.Rows+rows, append(r.Files, files...)
		if l.afterBatch != nil {
			if err := l.afterBatch(); err != nil {
				return r, err
			}
		}
	}
}
