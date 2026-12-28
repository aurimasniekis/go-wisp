package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Rows of what is said on other channels (docs/ios-app.md, "Rows from other
// channels"): how far their follower has read the items, and how it finds the
// rows it has made. Such rows have a Via.

// Following is how far an operator's items are read. Both are item ids.
type Following struct {
	Operator string
	From     string // the items up to it give no rows
	At       string // the newest one that was read
	Inner    string // the items up to it give no inner rows; empty: none does
	Workers  string // those up to it give no worker rows either
}

// begin has the logs that are open and not followed yet followed from the
// newest item up to until: from until itself when there is none, or the clock
// was ahead when it was made.
func begin(ctx context.Context, tx *store.Tx, until string) error {
	_, err := tx.ExecContext(ctx, `UPDATE app_operators SET (follow_from, followed) = (SELECT i.id, i.id FROM (
			SELECT COALESCE((SELECT MAX(id) FROM items WHERE trace = app_operators.operator AND id <= ?1), ?1) AS id) i)
		WHERE opened_at IS NOT NULL AND follow_from = ''`, until)
	return err
}

// BeginFollowing has the logs followed that were opened before anything
// followed them: from the item id until on.
func (l *Log) BeginFollowing(ctx context.Context, until string) error {
	var any bool
	err := l.db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_operators WHERE opened_at IS NOT NULL AND follow_from = '')`).Scan(&any)
	if err == nil && any {
		err = l.db.Tx(ctx, "applog.begin", func(tx *store.Tx) error { return begin(ctx, tx, until) })
	}
	if err != nil {
		return fmt.Errorf("applog: %w", err)
	}
	return nil
}

// Following returns the logs that are followed.
func (l *Log) Following(ctx context.Context) ([]Following, error) {
	rows, err := l.db.Read().QueryContext(ctx, `SELECT operator, follow_from, followed, inner_from, workers_from FROM app_operators
		WHERE opened_at IS NOT NULL AND follow_from <> '' ORDER BY operator`)
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	defer rows.Close()
	var out []Following
	for rows.Next() {
		var f Following
		if err := rows.Scan(&f.Operator, &f.From, &f.At, &f.Inner, &f.Workers); err != nil {
			return nil, fmt.Errorf("applog: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FollowedTo is the time up to which the operator's items are read, zero when
// nothing follows them: the app never opened the log.
func (l *Log) FollowedTo(ctx context.Context, operator string) (time.Time, error) {
	var at string
	err := l.db.Read().QueryRowContext(ctx, `SELECT followed FROM app_operators WHERE operator = ? AND opened_at IS NOT NULL`, operator).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("applog: %w", err)
	}
	return trace.TimeOf(at), nil
}

// Follow runs fn, which may be nil, like Write and notes in the same
// transaction that the items are read up to the id at.
func (l *Log) Follow(ctx context.Context, operator, at string, fn func(*Tx) error) error {
	told, err := l.transact(ctx, l.db, "applog.follow", operator, func(t *Tx) error {
		if fn != nil {
			if err := fn(t); err != nil {
				return err
			}
		}
		_, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET followed = ? WHERE operator = ?`, at, t.operator)
		return err
	})
	if told {
		l.changed(operator)
	}
	return err
}

// All of them repeat their indexes' conditions.
const (
	saidQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_ref
		WHERE operator = ? AND ref = ? AND ref <> '' AND kind = 'message' AND via <> '' AND sender = 'operator' AND written BETWEEN ? AND ? ORDER BY id`
	askedQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_ref
		WHERE operator = ? AND ref = ? AND ref <> '' AND kind = 'message' AND sender = 'operator' AND chat <> 0 ORDER BY id`
	madeQuery  = `SELECT EXISTS (SELECT 1 FROM app_messages WHERE operator = ? AND ref = ? AND ref <> '' AND kind = 'message' AND via <> '')`
	firstQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_delivery
		WHERE operator = ? AND turn = ? AND turn <> '' AND n = ? AND part = 1`
)

// sameMessage is how far apart the times of one message can be. A channel can
// give a message again with another time when its clock is ahead of ours. The
// time tells it from one with the same id of another account.
const sameMessage = time.Minute

func said(ctx context.Context, tx *store.Tx, operator, ref string, written time.Time) ([]Row, error) {
	return queryRows(ctx, tx, saidQuery, operator, ref, written.Add(-sameMessage).UnixMilli(), written.Add(sameMessage).UnixMilli())
}

// Said returns the rows, by id, of the operator's message ref, said at written
// on another channel.
func (t *Tx) Said(ref string, written time.Time) ([]Row, error) {
	return said(t.ctx, t.tx, t.operator, ref, written)
}

// Said is Tx.Said outside a write.
func (l *Log) Said(ctx context.Context, operator, ref string, written time.Time) (rows []Row, err error) {
	err = l.db.ReadTx(ctx, "applog.said", func(tx *store.Tx) error {
		rows, err = said(ctx, tx, operator, ref, written)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return rows, nil
}

// Asked returns the first row of the operator's newest message ref, wherever it
// was said; ErrNoRow when there is none.
func (t *Tx) Asked(ref string) (Row, error) {
	rows, err := queryRows(t.ctx, t.tx, askedQuery, t.operator, ref)
	if err != nil {
		return Row{}, err
	}
	if len(rows) == 0 {
		return Row{}, ErrNoRow
	}
	last := rows[len(rows)-1]
	i := slices.IndexFunc(rows, func(r Row) bool { return r.Via == last.Via && r.Written.Equal(last.Written) })
	return rows[i], nil
}

// Made says whether a row was made from the item id.
func (t *Tx) Made(id string) (yes bool, err error) {
	err = t.tx.QueryRowContext(t.ctx, madeQuery, t.operator, id).Scan(&yes)
	return yes, err
}

// First returns the first row of the delivery n of a turn; ErrNoRow when it has
// none.
func (t *Tx) First(turn string, n int) (Row, error) {
	r, err := scanRow(t.tx.QueryRowContext(t.ctx, firstQuery, t.operator, turn, n))
	return r, noRow(err)
}
