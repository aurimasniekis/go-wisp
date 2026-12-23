package live

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// The Front's own record of a note has id, not ID. +trace keeps the searches
// on the index by type: the brain's items are few, the operator's history is
// long.
const (
	noteQuery = `SELECT data FROM items
		WHERE type = 'brain.note' AND +trace = ? AND json_extract(data, '$.ID') = ?`
	// How the question of a note ended; no row while it is open.
	askEndQuery = `SELECT json_extract(data, '$.outcome') FROM items
		WHERE type = 'brain.ask_end' AND +trace = ? AND json_extract(data, '$.note') = ?
		ORDER BY json_extract(data, '$.outcome') = 'expired' DESC LIMIT 1`
)

// FindNote is the brain's note of that id to the operator, as the brain's
// brain.note item stored it; the zero Note when there is none. A question is
// Expired when the brain's brain.ask_end item says it ran out.
func (m *Manager) FindNote(ctx context.Context, operator, id string) (front.Note, error) {
	var n front.Note
	// An ordinary message's id, Telegram's or the app's: it carried no note.
	if strings.HasPrefix(id, "tg-") || strings.HasPrefix(id, "app-") {
		return n, nil
	}
	data, err := m.storedValue(ctx, noteQuery, operator, id)
	if err != nil || data == "" {
		return n, err
	}
	if err := json.Unmarshal([]byte(data), &n); err != nil {
		return front.Note{}, err
	}
	if n.Kind != front.NoteAsk || n.Expires.IsZero() || n.Expires.After(m.cfg.Now()) {
		return n, nil
	}
	end, err := m.storedValue(ctx, askEndQuery, operator, id)
	if err != nil {
		// The note is known all the same.
		m.cfg.Log.Warn("live: look up how a question ended", "operator", operator, "note", id, "err", err)
		return n, nil
	}
	n.Expired = end == "expired"
	return n, nil
}

// storedValue is the value query finds in the operator's items for the note id,
// or "". Items are written in the background, so when nothing is found, those
// on their way are written and it looks again.
func (m *Manager) storedValue(ctx context.Context, query, operator, id string) (string, error) {
	var v string
	read := func() error { return m.cfg.DB.Read().QueryRowContext(ctx, query, operator, id).Scan(&v) }
	err := read()
	if errors.Is(err, sql.ErrNoRows) && m.cfg.Flush != nil {
		if err := m.flush(ctx); err != nil {
			return "", err
		}
		err = read()
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// flush waits until the items emitted so far are written, or ctx ends.
func (m *Manager) flush(ctx context.Context) error {
	if m.cfg.Flush == nil {
		return nil
	}
	written := make(chan struct{})
	go func() {
		m.cfg.Flush()
		close(written)
	}()
	select {
	case <-written:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// replyNote is FindNote for the Front of an assistant with the brain b. A job
// the brain no longer has (a finished one, since pruned) would be refused a
// task, and the reply dropped: its note names no job, so that the Front starts
// a new one. The brain's own sessions count, not the stored ones: a new job
// may not be saved yet.
func (m *Manager) replyNote(ctx context.Context, operator string, b *brain.Supervisor, id string) (front.Note, error) {
	n, err := m.FindNote(ctx, operator, id)
	if n.Thread != "" && b != nil &&
		!slices.ContainsFunc(b.Sessions(), func(s brain.SessionView) bool { return s.Thread == n.Thread }) {
		n.Thread = ""
	}
	return n, err
}
