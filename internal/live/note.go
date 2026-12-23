package live

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// FindNote is the brain's note of that id to the operator, as the brain's
// brain.note item stored it; the zero Note when there is none.
func (m *Manager) FindNote(ctx context.Context, operator, id string) (front.Note, error) {
	// Items are written in the background: a note sent a moment ago may still
	// be on its way.
	if m.cfg.Flush != nil {
		written := make(chan struct{})
		go func() {
			m.cfg.Flush()
			close(written)
		}()
		select {
		case <-written:
		case <-ctx.Done():
			return front.Note{}, ctx.Err()
		}
	}
	var n front.Note
	var data string
	// The Front's own record of a note has id, not ID. +trace keeps the search
	// on the index by type: notes are few, the operator's history is long.
	err := m.cfg.DB.Read().QueryRowContext(ctx, `SELECT data FROM items
		WHERE type = 'brain.note' AND +trace = ? AND json_extract(data, '$.ID') = ?`, operator, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return n, nil
	}
	if err != nil {
		return n, err
	}
	err = json.Unmarshal([]byte(data), &n)
	return n, err
}
