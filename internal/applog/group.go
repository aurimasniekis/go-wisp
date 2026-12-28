package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/bits"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Groups the app sends (docs/ios-app.md, "Groups"): one row per send, under
// ids and a time the first one to arrive reserves for all.

// lateRow is how long after a group's first row another still gets its
// reserved id.
const lateRow = 10 * time.Minute

// insertGrouped stores the row of a group, at most 10 of them.
func (t *Tx) insertGrouped(r Row) (Row, error) {
	var size int
	var first, at, stored, used, removed, chat, talk int64
	bit := int64(1) << r.Group.Index
	err := t.tx.QueryRowContext(t.ctx, `SELECT size, first_id, at, stored_at, used, chat, talk FROM app_groups WHERE operator = ? AND key = ?`,
		t.operator, r.Group.Key).Scan(&size, &first, &at, &stored, &used, &chat, &talk)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return t.reserve(r)
	case err != nil:
		return r, err
	case size != r.Group.Size:
		return r, ErrGroupSize
	case chat != r.Chat:
		return r, ErrGroupChat
	case used&bit != 0:
		return r, ErrGroupIndex
	}
	// Into the talk of the first one. If that was deleted since, into the running
	// one, under a new id: a talk's id is the first id its rows can have, and must
	// be used up by the row that begins it.
	r.Talk = talk
	deleted := false
	if talk != 0 {
		if _, err := t.Talk(talk); errors.Is(err, ErrNoRow) {
			deleted = true
			if r.Talk, err = t.joinTalk(); err != nil {
				return r, err
			}
		} else if err != nil {
			return r, err
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_groups SET used = used | ? WHERE operator = ? AND key = ?`,
		bit, t.operator, r.Group.Key); err != nil {
		return r, err
	}
	if err := t.tx.QueryRowContext(t.ctx, `SELECT removed_to FROM app_operators WHERE operator = ?`, t.operator).Scan(&removed); err != nil {
		return r, err
	}
	r.ID, r.At = first+int64(r.Group.Index), fromMillis(at)
	// A row this late, or one whose id the app was told is gone, gets a new id.
	if deleted || t.now.Sub(fromMillis(stored)) > lateRow || r.ID <= removed {
		r.At = time.Time{}
		rows, err := t.Insert(r)
		if err != nil {
			return r, err
		}
		return rows[0], nil
	}
	return r, t.put(&r)
}

// insertSaid stores what the operator said in the app: in the Quick Chat it is
// part of the running talk.
func (t *Tx) insertSaid(r Row) (Row, error) {
	if r.Chat == QuickChat {
		talk, err := t.joinTalk()
		if err != nil {
			return r, err
		}
		r.Talk = talk
	}
	rows, err := t.Insert(r)
	if err != nil {
		return r, err
	}
	return rows[0], nil
}

// reserve stores the first row of a group to arrive, and reserves ids and a
// time for the others.
func (t *Tx) reserve(r Row) (Row, error) {
	var next, last int64
	if err := t.tx.QueryRowContext(t.ctx, `SELECT next_id, last_at FROM app_operators WHERE operator = ?`, t.operator).
		Scan(&next, &last); err != nil {
		return r, err
	}
	if next+int64(r.Group.Size)-1 > maxID {
		return r, ErrFull
	}
	if r.Chat == QuickChat {
		talk, err := t.joinTalk()
		if err != nil {
			return r, err
		}
		r.Talk = talk
	}
	now := t.now.UnixMilli()
	at := max(now, last)
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_groups (operator, key, size, first_id, at, stored_at, used, chat, talk)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.operator, r.Group.Key, r.Group.Size, next, at, now, int64(1)<<r.Group.Index, r.Chat, r.Talk); err != nil {
		return r, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET next_id = ?, last_at = ? WHERE operator = ?`,
		next+int64(r.Group.Size), at, t.operator); err != nil {
		return r, err
	}
	r.ID, r.At = next+int64(r.Group.Index), fromMillis(at)
	return r, t.put(&r)
}

// Gathered is what the log has of a group the app sends.
type Gathered struct {
	// Open are its rows that are queued or taken, by id.
	Open []Row
	// Begun says that a row of it had a Front turn, or never will have one.
	Begun bool
	// Complete says that every index was stored for.
	Complete bool
	// First is when its first row was stored.
	First time.Time
}

// The queries of Gather. The first repeats the condition of
// app_messages_open, the second looks only at the reserved ids.
const (
	groupOpenQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_open
		WHERE operator = ? AND state IN ('queued', 'taken') AND group_key = ? AND sender = 'operator' ORDER BY id`
	groupBegunQuery = `SELECT COUNT(*), COUNT(*) FILTER (WHERE state IN ('taken', 'done', 'failed')) FROM app_messages
		WHERE operator = ? AND id BETWEEN ? AND ? AND group_key = ?`
)

// Gather returns the group with this key.
func (l *Log) Gather(ctx context.Context, operator, key string) (g Gathered, err error) {
	err = l.db.ReadTx(ctx, "applog.group", func(tx *store.Tx) error {
		var size int
		var first, stored, used int64
		if err := tx.QueryRowContext(ctx, `SELECT size, first_id, stored_at, used FROM app_groups WHERE operator = ? AND key = ?`,
			operator, key).Scan(&size, &first, &stored, &used); err != nil {
			return err
		}
		g = Gathered{Complete: bits.OnesCount64(uint64(used)) >= size, First: fromMillis(stored)} //nolint:gosec // bits
		var there, begun int
		last := first + int64(size) - 1
		if err := tx.QueryRowContext(ctx, groupBegunQuery, operator, first, last, key).Scan(&there, &begun); err != nil {
			return err
		}
		if g.Open, err = queryRows(ctx, tx, groupOpenQuery, operator, key); err != nil {
			return err
		}
		for _, r := range g.Open {
			if r.ID < first || r.ID > last { // a late one, with an id of its own
				there++
			}
		}
		// Those that are missing were finished: nothing removes a row that waits.
		g.Begun = begun > 0 || there < bits.OnesCount64(uint64(used)) //nolint:gosec // bits
		return nil
	})
	if err != nil {
		return Gathered{}, fmt.Errorf("applog: %w", err)
	}
	return g, nil
}

// refRowsQuery repeats the condition of app_messages_ref.
const refRowsQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_ref
	WHERE operator = ? AND ref = ? AND ref <> '' AND kind = 'message' AND via = '' AND chat <> 0 ORDER BY id`

// AllByRef returns the app's rows the Front knows as ref, by id: the rows of a group
// that were one message to it.
func (l *Log) AllByRef(ctx context.Context, operator, ref string) (rows []Row, err error) {
	err = l.db.ReadTx(ctx, "applog.refs", func(tx *store.Tx) error {
		rows, err = queryRows(ctx, tx, refRowsQuery, operator, ref)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return rows, nil
}

func queryRows(ctx context.Context, tx *store.Tx, query string, args ...any) ([]Row, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
