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
	Chats       []ChatRows
}

// ChatRows is a chat with its newest rows.
type ChatRows struct {
	Chat
	Rows    []Row // oldest first
	HasMore bool  // there are older ones
}

// Snapshot returns the operator's chats, each with its newest rows, at most n
// (at least 1). The first one marks the log as opened.
func (l *Log) Snapshot(ctx context.Context, operator string, n int) (Snapshot, error) {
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
		ids, err := chatIDs(ctx, tx, operator)
		if err != nil {
			return err
		}
		for _, id := range ids {
			var c ChatRows
			if c.Chat, err = loadChat(ctx, tx, operator, id); err != nil {
				return err
			}
			if c.Rows, c.HasMore, err = page(ctx, tx, operator, id, 0, max(1, n), false); err != nil {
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
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM app_messages WHERE operator = ? AND chat = ?`,
			operator, chat).Scan(&last); err != nil {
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
		if err := t.touch(chat); err != nil {
			return err
		}
		_, err := t.tx.ExecContext(t.ctx, `UPDATE app_chats SET read_up_to = MAX(read_up_to, MIN(?, COALESCE(
				(SELECT MAX(id) FROM app_messages WHERE operator = ? AND chat = ?), 0)))
			WHERE operator = ? AND id = ?`, upTo, t.operator, chat, t.operator, chat)
		return err
	})
	if err != nil {
		return Chat{}, err
	}
	err = l.db.ReadTx(ctx, "applog.chat", func(tx *store.Tx) error {
		c, err = loadChat(ctx, tx, operator, chat)
		return err
	})
	if err != nil {
		return Chat{}, fmt.Errorf("applog: %w", err)
	}
	return c, nil
}

func chatIDs(ctx context.Context, tx *store.Tx, operator string) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM app_chats WHERE operator = ? ORDER BY id`, operator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// pageQuery repeats the condition of app_messages_talk: a page has as many
// messages as it can, however many inner rows are between them.
const (
	pageQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_talk
		WHERE operator = ? AND chat = ? AND id < ? AND kind = 'message' ORDER BY id DESC LIMIT ?`
	allPageQuery = `SELECT ` + rowColumns + ` FROM app_messages WHERE operator = ? AND chat = ? AND id < ? ORDER BY id DESC LIMIT ?`
)

// page reads the newest n rows of a chat below before (0: no bound), oldest
// first, and whether there are older ones; inner rows only with inner.
func page(ctx context.Context, tx *store.Tx, operator string, chat, before int64, n int, inner bool) ([]Row, bool, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	query := pageQuery
	if inner {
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
