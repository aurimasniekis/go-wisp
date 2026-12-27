package applog

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Retention (docs/ios-app.md, "Retention").

// Removed is what RemoveBefore removed of one operator's log.
type Removed struct {
	Operator string
	Rows     int
	Files    []string // ids whose bytes are to be deleted now
}

// removeBatch is how many rows one transaction removes: other writes wait for it.
const removeBatch = 1000

// RemoveBefore removes the rows stored before cutoff, per operator oldest first
// and without gaps, up to the first that is young enough or not finished. A row
// whose stored_at is ahead of the clock counts as old as the next row whose
// stored_at isn't. A file goes with the last row that names it. After an error,
// what it returns was removed all the same.
func (l *Log) RemoveBefore(ctx context.Context, cutoff time.Time) ([]Removed, error) {
	operators, err := l.operators(ctx)
	if err != nil {
		return nil, fmt.Errorf("applog: remove: %w", err)
	}
	var out []Removed
	for _, operator := range operators {
		r := Removed{Operator: operator}
		// What an error returns: what was removed of this operator too.
		failed := func(err error) ([]Removed, error) {
			if r.Rows > 0 {
				out = append(out, r)
			}
			return out, err
		}
		for {
			// Looked up outside a write first: a write wakes every stream.
			var upTo int64
			if err := l.db.ReadTx(ctx, "applog.old", func(tx *store.Tx) (err error) {
				upTo, err = removable(ctx, tx, operator, cutoff, l.now())
				return err
			}); err != nil {
				return failed(fmt.Errorf("applog: remove: %w", err))
			}
			if upTo == 0 {
				break
			}
			var rows int
			var files []string
			if err := l.Write(ctx, operator, func(t *Tx) (err error) {
				rows, files, err = t.remove(cutoff)
				return err
			}); err != nil {
				return failed(err)
			}
			if rows == 0 {
				break
			}
			r.Rows, r.Files = r.Rows+rows, append(r.Files, files...)
		}
		if r.Rows > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

// removable returns the id up to which the operator's rows can be removed, 0
// for none.
func removable(ctx context.Context, tx *store.Tx, operator string, cutoff, now time.Time) (int64, error) {
	var blocked, young sql.NullInt64
	// openQuery's index and condition: the first row that isn't finished.
	if err := tx.QueryRowContext(ctx, `SELECT MIN(id) FROM app_messages INDEXED BY app_messages_open
		WHERE operator = ? AND state IN ('queued', 'taken')`, operator).Scan(&blocked); err != nil {
		return 0, err
	}
	stop := int64(math.MaxInt64)
	if blocked.Valid {
		stop = blocked.Int64
	}
	if err := tx.QueryRowContext(ctx, `SELECT MIN(id) FROM (SELECT id FROM app_messages
		WHERE operator = ? AND stored_at >= ? AND stored_at <= ? ORDER BY id LIMIT 1)`,
		operator, cutoff.UnixMilli(), now.UnixMilli()).Scan(&young); err != nil {
		return 0, err
	}
	if young.Valid {
		stop = min(stop, young.Int64)
	}
	var upTo sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT MAX(id) FROM app_messages
		WHERE operator = ? AND id < ? AND stored_at < ? AND stored_at <= ?`,
		operator, stop, cutoff.UnixMilli(), now.UnixMilli()).Scan(&upTo)
	return upTo.Int64, err
}

// remove removes the oldest batch of removable rows, with one removed event,
// and returns how many and which files lost their last row. A topic goes with its
// last row.
func (t *Tx) remove(cutoff time.Time) (int, []string, error) {
	upTo, err := removable(t.ctx, t.tx, t.operator, cutoff, t.now)
	if err != nil || upTo == 0 {
		return 0, nil, err
	}
	batch, err := t.oldRows(`TRUE`, upTo, removeBatch)
	if err != nil || len(batch) == 0 {
		return 0, nil, err
	}
	last := batch[len(batch)-1].id
	topics := map[int64]bool{}
	for _, o := range batch {
		if o.chat == 0 {
			continue // deleted before, and shown nowhere
		}
		if err := t.touchRow(o.chat, o.topic); err != nil {
			return 0, nil, err
		}
		if o.topic != 0 {
			topics[o.topic] = true
		}
	}
	files, err := t.erase(batch, `TRUE`)
	if err != nil {
		return 0, nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET removed_to = MAX(removed_to, ?) WHERE operator = ?`,
		last, t.operator); err != nil {
		return 0, nil, err
	}
	if err := t.event(eventRemoved, last); err != nil {
		return 0, nil, err
	}
	for _, topic := range slices.Sorted(maps.Keys(topics)) {
		newest, err := newestRow(t.ctx, t.tx, t.operator, topic)
		if err != nil {
			return 0, nil, err
		}
		if newest == 0 {
			if err := t.endTopic(topic); err != nil {
				return 0, nil, err
			}
		}
	}
	return len(batch), files, nil
}

// oldRow is a row that is about to be removed.
type oldRow struct {
	id, chat, topic int64
	file            string
	clientID        sql.NullInt64
}

// oldRows returns the operator's oldest rows up to an id for which where holds,
// at most limit.
func (t *Tx) oldRows(where string, upTo int64, limit int) (out []oldRow, err error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT id, chat, topic, file, client_id FROM app_messages
		WHERE operator = ? AND `+where+` AND id <= ? ORDER BY id LIMIT ?`, t.operator, upTo, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var o oldRow
		if err := rows.Scan(&o.id, &o.chat, &o.topic, &o.file, &o.clientID); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// erase deletes a batch: all the rows up to its last one for which where holds.
// A file goes with the last row that names it, wherever that is; erase returns
// those.
func (t *Tx) erase(batch []oldRow, where string) ([]string, error) {
	for _, o := range batch {
		// The stored answer of a send keeps only what says which file it was.
		if o.file != "" && o.clientID.Valid {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_sends SET file = COALESCE((SELECT json_object('id', file,
				'kind', kind, 'size', size, 'gone', json('true')) FROM app_files WHERE operator = ?1 AND file = ?2), '')
				WHERE operator = ?1 AND client_id = ?3`, t.operator, o.file, o.clientID.Int64); err != nil {
				return nil, err
			}
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM app_messages WHERE operator = ? AND id <= ? AND `+where,
		t.operator, batch[len(batch)-1].id); err != nil {
		return nil, err
	}
	var files []string
	seen := map[string]bool{}
	now := t.now.UnixMilli()
	for _, o := range batch {
		if o.file == "" || seen[o.file] {
			continue
		}
		seen[o.file] = true
		left, err := queryIDs(t.ctx, t.tx, fileRowsQuery, t.operator, o.file)
		if err != nil {
			return nil, err
		}
		if len(left) > 0 {
			continue
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_files SET gone_at = COALESCE(gone_at, ?), name = '', waveform = ''
			WHERE operator = ? AND file = ?`, now, t.operator, o.file); err != nil {
			return nil, err
		}
		thumbs, err := dropThumbnails(t.ctx, t.tx, t.operator, o.file, now)
		if err != nil {
			return nil, err
		}
		files = append(append(files, o.file), thumbs...)
	}
	return files, nil
}
