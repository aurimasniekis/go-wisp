// Package brainstate keeps one operator's brain sessions in the main
// database (docs/brain.md, "Stored state"), so a restarted brain picks up
// its holds, open questions and conversations where they were.
package brainstate

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// DefaultKeep is how long a done or failed session is kept, so the
// operator's follow-up on its thread still reaches it.
const DefaultKeep = 7 * 24 * time.Hour

// Store is a brain.Store over the brain_sessions table.
type Store struct {
	db       *store.DB
	operator string
	// Keep is how long done and failed sessions are kept; DefaultKeep when
	// zero.
	Keep time.Duration
	// Now replaces time.Now (tests).
	Now func() time.Time
}

var _ brain.Store = (*Store)(nil)

// New returns the operator's store.
func New(db *store.DB, operator string) *Store { return &Store{db: db, operator: operator} }

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Load drops done and failed sessions older than Keep, then returns the
// rest, oldest first.
func (s *Store) Load(ctx context.Context) ([]brain.SessionView, error) {
	keep := s.Keep
	if keep == 0 {
		keep = DefaultKeep
	}
	if _, err := s.db.Write().ExecContext(ctx, `DELETE FROM brain_sessions WHERE operator = ? AND state IN (?, ?) AND updated < ?`,
		s.operator, brain.StateDone, brain.StateFailed, s.now().Add(-keep).UnixMicro()); err != nil {
		return nil, fmt.Errorf("brainstate: prune: %w", err)
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT doc FROM brain_sessions WHERE operator = ? ORDER BY started, thread`, s.operator)
	if err != nil {
		return nil, fmt.Errorf("brainstate: load: %w", err)
	}
	defer rows.Close()
	var out []brain.SessionView
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			return nil, fmt.Errorf("brainstate: load: %w", err)
		}
		var v brain.SessionView
		if err := json.Unmarshal([]byte(doc), &v); err != nil {
			return nil, fmt.Errorf("brainstate: load: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("brainstate: load: %w", err)
	}
	return out, nil
}

// Save writes the sessions in one transaction.
func (s *Store) Save(ctx context.Context, sessions []brain.SessionView) error {
	if len(sessions) == 0 {
		return nil
	}
	now := s.now().UnixMicro()
	return s.db.Tx(ctx, "brainstate.save", func(tx *store.Tx) error {
		for _, v := range sessions {
			doc, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO brain_sessions (operator, thread, state, started, updated, doc) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (operator, thread) DO UPDATE SET state = excluded.state, updated = excluded.updated, doc = excluded.doc`,
				s.operator, v.Thread, v.State, v.Started.UnixMicro(), now, string(doc)); err != nil {
				return fmt.Errorf("brainstate: save: %w", err)
			}
		}
		return nil
	})
}
