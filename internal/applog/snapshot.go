package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Snapshot is what a phone starts from: everything in it is of one moment, so
// that the events after Cursor are exactly what changed since.
type Snapshot struct {
	Cursor      Cursor
	RemovedUpTo int64 // the rows up to this id are gone
	UnreadTotal int   // of all chats, each row once; with topics
	Chats       []ChatRows
}

// ChatRows is a chat with its newest rows.
type ChatRows struct {
	Chat
	Rows    []Row // oldest first
	HasMore bool  // there are older ones
}

// Snapshot returns the operator's Quick Chat with its newest rows, at most n (at
// least 1). The first one marks the log as opened.
func (l *Log) Snapshot(ctx context.Context, operator string, n int) (Snapshot, error) {
	return l.snapshot(ctx, operator, n, -1)
}

// TopicSnapshot is Snapshot with all topics, each with at most each rows; an
// archived one has none.
func (l *Log) TopicSnapshot(ctx context.Context, operator string, n, each int) (Snapshot, error) {
	return l.snapshot(ctx, operator, n, max(0, each))
}

// snapshot leaves the topics out when each is below 0.
func (l *Log) snapshot(ctx context.Context, operator string, n, each int) (Snapshot, error) {
	if err := l.opened(ctx, operator); err != nil {
		return Snapshot{}, fmt.Errorf("applog: %w", err)
	}
	var s Snapshot
	err := l.db.ReadTx(ctx, "applog.snapshot", func(tx *store.Tx) (err error) {
		s = Snapshot{}
		if s.Cursor, err = newest(ctx, tx, operator); err != nil {
			return err
		}
		if l.afterCursor != nil {
			l.afterCursor()
		}
		if err := tx.QueryRowContext(ctx, `SELECT removed_to FROM app_operators WHERE operator = ?`, operator).
			Scan(&s.RemovedUpTo); err != nil {
			return err
		}
		var chats []Chat
		if each < 0 {
			c, err := loadChat(ctx, tx, operator, QuickChat)
			if err != nil {
				return err
			}
			chats = []Chat{c}
		} else {
			if s.UnreadTotal, err = unreadTotal(ctx, tx, operator); err != nil {
				return err
			}
			if chats, err = allChats(ctx, tx, operator); err != nil {
				return err
			}
		}
		for _, chat := range chats {
			c, most := ChatRows{Chat: chat}, max(1, n)
			switch {
			case chat.Topic.Archived:
				most = 0
			case chat.ID != QuickChat:
				most = each
			}
			if c.Rows, c.HasMore, err = page(ctx, tx, operator, chat.ID, 0, most, false); err != nil {
				return err
			}
			s.Chats = append(s.Chats, c)
		}
		return nil
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("applog: %w", err)
	}
	return s, nil
}

// opened sets the time of the operator's first snapshot, once, and that what is
// said on other channels is followed from then on.
func (l *Log) opened(ctx context.Context, operator string) error {
	var at sql.NullInt64
	err := l.db.Read().QueryRowContext(ctx, `SELECT opened_at FROM app_operators WHERE operator = ?`, operator).Scan(&at)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if at.Valid {
		return nil
	}
	return l.Write(ctx, operator, func(t *Tx) error {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET opened_at = ? WHERE operator = ? AND opened_at IS NULL`,
			t.now.UnixMilli(), t.operator); err != nil {
			return err
		}
		return begin(t.ctx, t.tx, trace.NewID(t.now))
	})
}

// History returns the newest rows of a chat with an id below before (0: the
// newest of all), oldest first and at most n (at least 1), and whether there
// are older ones, inner rows left out. The error is ErrNoChat for a chat the
// operator doesn't have.
func (l *Log) History(ctx context.Context, operator string, chat, before int64, n int) (rows []Row, more bool, err error) {
	return l.history(ctx, operator, chat, before, n, false)
}

// AllHistory is History with the inner rows.
func (l *Log) AllHistory(ctx context.Context, operator string, chat, before int64, n int) (rows []Row, more bool, err error) {
	return l.history(ctx, operator, chat, before, n, true)
}

func (l *Log) history(ctx context.Context, operator string, chat, before int64, n int, inner bool) (rows []Row, more bool, err error) {
	err = l.db.ReadTx(ctx, "applog.history", func(tx *store.Tx) error {
		// Every operator has the Quick Chat, also before anything was stored.
		if chat != QuickChat {
			if _, err := loadChat(ctx, tx, operator, chat); err != nil {
				return err
			}
		}
		rows, more, err = page(ctx, tx, operator, chat, before, max(1, n), inner)
		return err
	})
	if err != nil {
		return nil, false, fmt.Errorf("applog: %w", err)
	}
	return rows, more, nil
}

// MarkRead moves a chat's read marker forward to the row upTo, no further than
// the chat's newest row, and returns the chat as it is then. The error is
// ErrNoChat for a chat the operator doesn't have. A read that moves nothing
// writes nothing and wakes no stream.
func (l *Log) MarkRead(ctx context.Context, operator string, chat, upTo int64) (Chat, error) {
	// The marker never moves back, so what another device does meanwhile can't
	// make "nothing to move" wrong. A move is decided again in the write.
	var c Chat
	var moves bool
	err := l.db.ReadTx(ctx, "applog.chat", func(tx *store.Tx) (err error) {
		moves = false
		c, err = loadChat(ctx, tx, operator, chat)
		// Every operator has the Quick Chat: the write makes it.
		if errors.Is(err, ErrNoChat) && chat == QuickChat {
			moves = true
			return nil
		}
		if err != nil {
			return err
		}
		var last int64
		if last, err = newestRow(ctx, tx, operator, chat); err != nil {
			return err
		}
		moves = min(upTo, last) > c.ReadUpTo
		return nil
	})
	if err != nil {
		return Chat{}, fmt.Errorf("applog: %w", err)
	}
	if !moves {
		return c, nil
	}
	err = l.Write(ctx, operator, func(t *Tx) error {
		// The other places that show what is read now.
		if err := t.touchRow(QuickChat, chat); err != nil {
			return err
		}
		last, err := newestRow(t.ctx, t.tx, t.operator, chat)
		if err != nil {
			return err
		}
		to := min(upTo, last)
		if chat == QuickChat {
			topics, err := queryIDs(t.ctx, t.tx, readTopicsQuery, t.operator, t.before[chat].ReadUpTo, to)
			if err != nil {
				return err
			}
			for _, topic := range topics {
				if err := t.touch(topic); err != nil {
					return err
				}
			}
		}
		_, err = t.tx.ExecContext(t.ctx, `UPDATE app_chats SET read_up_to = MAX(read_up_to, ?) WHERE operator = ? AND id = ?`,
			to, t.operator, chat)
		return err
	})
	if err != nil {
		return Chat{}, err
	}
	return l.chatNow(ctx, operator, chat)
}

const (
	newestRowQuery      = `SELECT COALESCE(MAX(id), 0) FROM app_messages WHERE operator = ? AND chat = ?`
	newestTopicRowQuery = `SELECT COALESCE(MAX(id), 0) FROM app_messages INDEXED BY app_messages_topic WHERE operator = ? AND topic = ? AND topic <> 0`
	// readTopicsQuery are the topics of the Quick Chat's unread rows between two
	// markers.
	readTopicsQuery = `SELECT DISTINCT topic FROM app_messages INDEXED BY app_messages_unread
		WHERE operator = ? AND chat = 1 AND id > ? AND id <= ? AND kind = 'message' AND sender = 'assistant' AND via = '' AND topic <> 0`
)

// newestRow returns the id of a chat's newest row, 0 without one.
func newestRow(ctx context.Context, tx *store.Tx, operator string, chat int64) (id int64, err error) {
	query := newestRowQuery
	if chat != QuickChat {
		query = newestTopicRowQuery
	}
	err = tx.QueryRowContext(ctx, query, operator, chat).Scan(&id)
	return id, err
}

// allChats returns the Quick Chat and the topics that aren't deleted, by id.
func allChats(ctx context.Context, tx *store.Tx, operator string) ([]Chat, error) {
	rows, err := tx.QueryContext(ctx, chatsQuery+` AND c.deleted_at IS NULL ORDER BY c.id`, operator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		c, err := scanChat(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// pageQuery repeats the condition of app_messages_talk: a page has as many
// messages as it can, however many inner rows are between them.
const (
	pageQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_talk
		WHERE operator = ? AND chat = ? AND id < ? AND kind = 'message' ORDER BY id DESC LIMIT ?`
	allPageQuery = `SELECT ` + rowColumns + ` FROM app_messages WHERE operator = ? AND chat = ? AND id < ? ORDER BY id DESC LIMIT ?`

	topicPageQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_topic_talk
		WHERE operator = ? AND topic = ? AND topic <> 0 AND id < ? AND kind = 'message' ORDER BY id DESC LIMIT ?`
	allTopicPageQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_topic
		WHERE operator = ? AND topic = ? AND topic <> 0 AND id < ? ORDER BY id DESC LIMIT ?`
)

// page reads the newest n rows of a chat below before (0: no bound), oldest
// first, and whether there are older ones; inner rows only with inner.
func page(ctx context.Context, tx *store.Tx, operator string, chat, before int64, n int, inner bool) ([]Row, bool, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	query := pageQuery
	switch {
	case chat != QuickChat && inner:
		query = allTopicPageQuery
	case chat != QuickChat:
		query = topicPageQuery
	case inner:
		query = allPageQuery
	}
	rows, err := tx.QueryContext(ctx, query, operator, chat, before, n+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > n
	if more {
		out = out[:n]
	}
	slices.Reverse(out)
	rows.Close() // before the next query of this transaction
	for i := range out {
		if err := withFiles(ctx, tx, operator, &out[i]); err != nil {
			return nil, false, err
		}
	}
	return out, more, nil
}
