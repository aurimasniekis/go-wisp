// Package config stores Wisp's configuration as resources: one row per
// operator, persona, source, MCP server, routine or settings document, each
// a JSON document with a revision ("Configuration as resources" in
// docs/console.md). It knows nothing of what the documents mean: a Check
// hook, run in the same transaction as every write, validates the whole
// configuration, and every write is recorded in the change feed.
package config

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/sqlitedb"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Resource is one configuration resource.
type Resource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	// Position orders resources of one kind where order matters.
	Position int `json:"position"`
	// Doc is the resource's JSON document.
	Doc       json.RawMessage `json:"doc"`
	Revision  int64           `json:"revision"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by,omitempty"`
}

// Querier reads within a transaction or outside one.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store reads and writes resources.
type Store struct {
	db   *store.DB
	feed *changefeed.Recorder
	// check validates the configuration as the transaction sees it, before
	// it commits; a non-nil error rolls the write back.
	check func(ctx context.Context, q Querier) error
}

// New returns a Store. feed and check may be nil.
func New(db *store.DB, feed *changefeed.Recorder, check func(ctx context.Context, q Querier) error) *Store {
	return &Store{db: db, feed: feed, check: check}
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// ValidID reports whether id can name a resource: 1 to 64 letters, digits,
// '_', '.' and '-', starting with a letter or digit.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// List returns the resources of kind, in position then id order.
func List(ctx context.Context, q Querier, kind string) ([]Resource, error) {
	rows, err := q.QueryContext(ctx, `SELECT kind, id, position, doc, revision, created_at, updated_at, updated_by
		FROM resources WHERE kind = ? ORDER BY position, id`, kind)
	if err != nil {
		return nil, fmt.Errorf("config: list %s: %w", kind, err)
	}
	defer rows.Close()
	var out []Resource
	for rows.Next() {
		r, err := scan(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("config: list %s: %w", kind, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Get returns one resource; an apperr not_found error when there is none.
func Get(ctx context.Context, q Querier, kind, id string) (Resource, error) {
	r, err := scan(q.QueryRowContext(ctx, `SELECT kind, id, position, doc, revision, created_at, updated_at, updated_by
		FROM resources WHERE kind = ? AND id = ?`, kind, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return r, apperr.New(apperr.CodeNotFound, "%s %q not found", kind, id)
	}
	if err != nil {
		return r, fmt.Errorf("config: get %s %s: %w", kind, id, err)
	}
	return r, nil
}

func scan(scan func(...any) error) (Resource, error) {
	var r Resource
	var doc string
	var created, updated int64
	if err := scan(&r.Kind, &r.ID, &r.Position, &doc, &r.Revision, &created, &updated, &r.UpdatedBy); err != nil {
		return r, err
	}
	r.Doc = json.RawMessage(doc)
	r.CreatedAt, r.UpdatedAt = sqlitedb.FromMicros(created), sqlitedb.FromMicros(updated)
	return r, nil
}

// List returns the resources of kind.
func (s *Store) List(ctx context.Context, kind string) ([]Resource, error) {
	return List(ctx, s.db.Read(), kind)
}

// Get returns one resource.
func (s *Store) Get(ctx context.Context, kind, id string) (Resource, error) {
	return Get(ctx, s.db.Read(), kind, id)
}

// Write is one change: a put, or a delete when Delete is set.
type Write struct {
	Kind, ID string
	Position int
	Doc      json.RawMessage
	Delete   bool
	// IfMatch is the revision the caller last saw; 0 skips the check (a
	// create, or an unconditional write such as a seed).
	IfMatch int64
	// Create refuses to replace an existing resource.
	Create bool
}

// Apply runs writes in one transaction, then the check, and records each in
// the change feed. It returns the resources as written (zero for deletes).
// Errors are apperr errors: invalid ids or documents, not_found,
// already_exists, precondition_failed for a stale IfMatch, or what the check
// reports.
func (s *Store) Apply(ctx context.Context, by string, writes ...Write) ([]Resource, error) {
	return s.ApplyWith(ctx, by, nil, writes...)
}

// ApplyWith is Apply with one more write in the same transaction, when with is
// set.
func (s *Store) ApplyWith(ctx context.Context, by string, with func(*store.Tx) error, writes ...Write) ([]Resource, error) {
	out := make([]Resource, len(writes))
	err := s.db.Tx(ctx, "config.apply", func(tx *store.Tx) error {
		for i, w := range writes {
			r, err := s.apply(ctx, tx, by, w)
			if err != nil {
				return err
			}
			out[i] = r
		}
		if with != nil {
			if err := with(tx); err != nil {
				return err
			}
		}
		if s.check != nil {
			return s.check(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Replace deletes every resource of the given kinds and writes the new ones,
// in one transaction (wisp import, seeding), with one more write in it when
// with is set.
func (s *Store) Replace(ctx context.Context, by string, kinds []string, writes []Write, with func(*store.Tx) error) error {
	return s.db.Tx(ctx, "config.replace", func(tx *store.Tx) error {
		for _, k := range kinds {
			rs, err := List(ctx, tx, k)
			if err != nil {
				return err
			}
			for _, r := range rs {
				if _, err := s.apply(ctx, tx, by, Write{Kind: k, ID: r.ID, Delete: true}); err != nil {
					return err
				}
			}
		}
		for _, w := range writes {
			if _, err := s.apply(ctx, tx, by, w); err != nil {
				return err
			}
		}
		if with != nil {
			if err := with(tx); err != nil {
				return err
			}
		}
		if s.check != nil {
			return s.check(ctx, tx)
		}
		return nil
	})
}

func (s *Store) apply(ctx context.Context, tx *store.Tx, by string, w Write) (Resource, error) {
	if !ValidID(w.ID) {
		return Resource{}, apperr.New(apperr.CodeInvalid, "%s id %q: use 1 to 64 letters, digits, '_', '.' and '-'", w.Kind, w.ID)
	}
	cur, err := Get(ctx, tx, w.Kind, w.ID)
	exists := err == nil
	if err != nil && !errors.Is(err, apperr.ErrNotFound) {
		return Resource{}, err
	}
	switch {
	case w.Create && exists:
		return Resource{}, apperr.New(apperr.CodeAlreadyExists, "%s %q already exists", w.Kind, w.ID)
	case (w.Delete || w.IfMatch != 0) && !exists:
		return Resource{}, apperr.New(apperr.CodeNotFound, "%s %q not found", w.Kind, w.ID)
	case w.IfMatch != 0 && w.IfMatch != cur.Revision:
		return Resource{}, apperr.New(apperr.CodePrecondition, "%s %q changed: revision %d, not %d", w.Kind, w.ID, cur.Revision, w.IfMatch)
	}
	now := tx.NowMicros()
	action := changefeed.Updated
	r := Resource{Kind: w.Kind, ID: w.ID}
	switch {
	case w.Delete:
		if _, err := tx.ExecContext(ctx, `DELETE FROM resources WHERE kind = ? AND id = ?`, w.Kind, w.ID); err != nil {
			return r, fmt.Errorf("config: delete %s %s: %w", w.Kind, w.ID, err)
		}
		action, r.Revision = changefeed.Deleted, cur.Revision+1
	default:
		if !json.Valid(w.Doc) || len(w.Doc) == 0 || w.Doc[0] != '{' {
			return r, apperr.New(apperr.CodeInvalid, "%s %q: the document is not a JSON object", w.Kind, w.ID)
		}
		r.Position, r.Doc, r.UpdatedBy = w.Position, w.Doc, by
		r.UpdatedAt = sqlitedb.FromMicros(now)
		if exists {
			r.Revision, r.CreatedAt = cur.Revision+1, cur.CreatedAt
			_, err = tx.ExecContext(ctx, `UPDATE resources SET position = ?, doc = ?, revision = ?, updated_at = ?, updated_by = ?
				WHERE kind = ? AND id = ?`, w.Position, string(w.Doc), r.Revision, now, by, w.Kind, w.ID)
		} else {
			action, r.Revision, r.CreatedAt = changefeed.Created, 1, r.UpdatedAt
			_, err = tx.ExecContext(ctx, `INSERT INTO resources (kind, id, position, doc, revision, created_at, updated_at, updated_by)
				VALUES (?, ?, ?, ?, 1, ?, ?, ?)`, w.Kind, w.ID, w.Position, string(w.Doc), now, now, by)
		}
		if err != nil {
			return r, fmt.Errorf("config: write %s %s: %w", w.Kind, w.ID, err)
		}
	}
	if s.feed != nil {
		if _, err := s.feed.Record(ctx, tx, changefeed.Change{Type: w.Kind, ID: w.ID, Action: action, Version: r.Revision}); err != nil {
			return r, err
		}
	}
	return r, nil
}
