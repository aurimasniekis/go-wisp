// Package prompts keeps the prompts the Front and the brain run with, as
// go-spaceman keeps its prompts: each prompt has at most one draft and
// immutable numbered versions; publishing makes the draft the next version,
// rolling back publishes an old body again, and any two versions can be
// diffed ("Configuration as resources" in docs/console.md).
package prompts

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// The prompts Wisp runs with.
const (
	Front = "front" // the Front's prompt template
	Brain = "brain" // the brain sessions' instructions
)

// MaxBody bounds a prompt's text.
const MaxBody = 200 << 10

// Version states.
const (
	Draft     = "draft"
	Published = "published"
)

// Prompt is a prompt and its versions, newest first.
type Prompt struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Revision    int64     `json:"revision"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Draft is the unpublished draft, if any.
	Draft *Version `json:"draft,omitempty"`
	// Latest is the newest published version, if any.
	Latest   *Version  `json:"latest,omitempty"`
	Versions []Version `json:"versions,omitempty"`
}

// Version is one version of a prompt.
type Version struct {
	ID       string `json:"id"`
	PromptID string `json:"prompt_id"`
	// Number is 1, 2, ... once published; 0 for the draft.
	Number      int        `json:"number"`
	State       string     `json:"state"`
	Body        string     `json:"body"`
	Notes       string     `json:"notes,omitempty"`
	SHA256      string     `json:"sha256"`
	Revision    int64      `json:"revision"`
	CreatedAt   time.Time  `json:"created_at"`
	CreatedBy   string     `json:"created_by,omitempty"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	PublishedBy string     `json:"published_by,omitempty"`
}

// Ref names the version a turn ran with, for its items.
func (v Version) Ref() string { return fmt.Sprintf("%s@%d", v.PromptID, v.Number) }

// Store reads and writes prompts.
type Store struct {
	db   *store.DB
	feed *changefeed.Recorder
}

// New returns a Store; feed may be nil.
func New(db *store.DB, feed *changefeed.Recorder) *Store { return &Store{db: db, feed: feed} }

var ids ulid.Generator

func digest(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

const versionCols = `id, prompt_id, number, state, body, notes, sha256, revision, created_at, created_by, published_at, published_by`

func scanVersion(scan func(...any) error) (Version, error) {
	var v Version
	var created int64
	var published sql.NullInt64
	err := scan(&v.ID, &v.PromptID, &v.Number, &v.State, &v.Body, &v.Notes, &v.SHA256, &v.Revision, &created, &v.CreatedBy, &published, &v.PublishedBy)
	v.CreatedAt = store.FromMicros(created)
	if published.Valid {
		t := store.FromMicros(published.Int64)
		v.PublishedAt = &t
	}
	return v, err
}

// Latest returns the newest published version of a prompt, through q (a
// transaction or a pool).
func Latest(ctx context.Context, q config.Querier, promptID string) (Version, error) {
	v, err := scanVersion(q.QueryRowContext(ctx, `SELECT `+versionCols+` FROM prompt_versions
		WHERE prompt_id = ? AND state = 'published' ORDER BY number DESC LIMIT 1`, promptID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return v, apperr.New(apperr.CodeNotFound, "prompt %q has no published version", promptID)
	}
	return v, err
}

// List returns every prompt with its draft and latest version, without the
// version list.
func (s *Store) List(ctx context.Context) ([]Prompt, error) {
	idList, err := s.ids(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Prompt, 0, len(idList))
	for _, id := range idList {
		p, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		p.Versions = nil
		out = append(out, p)
	}
	return out, nil
}

func (s *Store) ids(ctx context.Context) ([]string, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id FROM prompts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Get returns a prompt with all its versions.
func (s *Store) Get(ctx context.Context, id string) (Prompt, error) {
	return get(ctx, s.db.Read(), id)
}

func get(ctx context.Context, q config.Querier, id string) (Prompt, error) {
	var p Prompt
	var created, updated int64
	err := q.QueryRowContext(ctx, `SELECT id, name, description, revision, created_at, updated_at FROM prompts WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &p.Description, &p.Revision, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return p, apperr.New(apperr.CodeNotFound, "prompt %q not found", id)
	}
	if err != nil {
		return p, err
	}
	p.CreatedAt, p.UpdatedAt = store.FromMicros(created), store.FromMicros(updated)
	rows, err := q.QueryContext(ctx, `SELECT `+versionCols+` FROM prompt_versions WHERE prompt_id = ?
		ORDER BY state = 'published', number DESC`, id)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanVersion(rows.Scan)
		if err != nil {
			return p, err
		}
		switch {
		case v.State == Draft:
			d := v
			p.Draft = &d
		case p.Latest == nil:
			l := v
			p.Latest = &l
		}
		p.Versions = append(p.Versions, v)
	}
	return p, rows.Err()
}

// Version returns one version by id.
func (s *Store) Version(ctx context.Context, id string) (Version, error) {
	v, err := scanVersion(s.db.Read().QueryRowContext(ctx, `SELECT `+versionCols+` FROM prompt_versions WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return v, apperr.New(apperr.CodeNotFound, "prompt version %q not found", id)
	}
	return v, err
}

func checkBody(body string) error {
	if strings.TrimSpace(body) == "" {
		return apperr.New(apperr.CodeInvalid, "the prompt is empty")
	}
	if len(body) > MaxBody {
		return apperr.New(apperr.CodeInvalid, "the prompt is longer than %d bytes", MaxBody)
	}
	return nil
}

// Create adds a prompt and publishes body as its version 1.
func (s *Store) Create(ctx context.Context, by, id, name, description, body string) (Prompt, error) {
	if !config.ValidID(id) {
		return Prompt{}, apperr.New(apperr.CodeInvalid, "prompt id %q: use 1 to 64 letters, digits, '_', '.' and '-'", id)
	}
	if err := checkBody(body); err != nil {
		return Prompt{}, err
	}
	var out Prompt
	err := s.db.Tx(ctx, "prompts.create", func(tx *store.Tx) error {
		now := tx.Now().UnixMicro()
		if _, err := tx.ExecContext(ctx, `INSERT INTO prompts (id, name, description, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			id, name, description, now, now); err != nil {
			if sqlitedb.IsConstraint(err) {
				return apperr.New(apperr.CodeAlreadyExists, "prompt %q already exists", id)
			}
			return err
		}
		if _, err := s.insertPublished(ctx, tx, by, id, body, "", 1); err != nil {
			return err
		}
		if err := s.record(ctx, tx, id, changefeed.Created, 1); err != nil {
			return err
		}
		var err error
		out, err = get(ctx, tx, id)
		return err
	})
	return out, err
}

func (s *Store) insertPublished(ctx context.Context, tx *store.Tx, by, promptID, body, notes string, number int) (Version, error) {
	now := tx.Now().UnixMicro()
	v := Version{ID: ids.New().String(), PromptID: promptID, Number: number, State: Published, Body: body, Notes: notes,
		SHA256: digest(body), Revision: 1, CreatedAt: store.FromMicros(now), CreatedBy: by, PublishedBy: by}
	t := v.CreatedAt
	v.PublishedAt = &t
	_, err := tx.ExecContext(ctx, `INSERT INTO prompt_versions (`+versionCols+`) VALUES (?, ?, ?, 'published', ?, ?, ?, 1, ?, ?, ?, ?)`,
		v.ID, promptID, number, body, notes, v.SHA256, now, by, now, by)
	return v, err
}

func (s *Store) record(ctx context.Context, tx *store.Tx, id, action string, version int64) error {
	if s.feed == nil {
		return nil
	}
	_, err := s.feed.Record(ctx, tx, changefeed.Change{Type: "prompt", ID: id, Action: action, Version: version})
	return err
}

// touch bumps the prompt's revision, so that a client watching it re-reads.
func (s *Store) touch(ctx context.Context, tx *store.Tx, id string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `UPDATE prompts SET revision = revision + 1, updated_at = ? WHERE id = ? RETURNING revision`,
		tx.Now().UnixMicro(), id).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, apperr.New(apperr.CodeNotFound, "prompt %q not found", id)
	}
	return rev, err
}

// SaveDraft writes the draft. ifMatch is the draft's revision; 0 starts a
// draft, which fails with a conflict when one exists.
func (s *Store) SaveDraft(ctx context.Context, by, promptID, body, notes string, ifMatch int64) (Version, error) {
	if err := checkBody(body); err != nil {
		return Version{}, err
	}
	var out Version
	err := s.db.Tx(ctx, "prompts.draft", func(tx *store.Tx) error {
		p, err := get(ctx, tx, promptID)
		if err != nil {
			return err
		}
		now := tx.Now().UnixMicro()
		switch {
		case p.Draft == nil && ifMatch != 0:
			return apperr.New(apperr.CodePrecondition, "prompt %q has no draft", promptID)
		case p.Draft == nil:
			out = Version{ID: ids.New().String(), PromptID: promptID, State: Draft, Body: body, Notes: notes, SHA256: digest(body),
				Revision: 1, CreatedAt: store.FromMicros(now), CreatedBy: by}
			_, err = tx.ExecContext(ctx, `INSERT INTO prompt_versions (`+versionCols+`) VALUES (?, ?, 0, 'draft', ?, ?, ?, 1, ?, ?, NULL, '')`,
				out.ID, promptID, body, notes, out.SHA256, now, by)
		case ifMatch == 0:
			return apperr.New(apperr.CodeConflict, "prompt %q already has a draft: save it with its revision", promptID)
		case ifMatch != p.Draft.Revision:
			return apperr.New(apperr.CodePrecondition, "the draft changed: revision %d, not %d", p.Draft.Revision, ifMatch)
		default:
			out = *p.Draft
			out.Body, out.Notes, out.SHA256, out.Revision = body, notes, digest(body), p.Draft.Revision+1
			_, err = tx.ExecContext(ctx, `UPDATE prompt_versions SET body = ?, notes = ?, sha256 = ?, revision = ? WHERE id = ?`,
				body, notes, out.SHA256, out.Revision, out.ID)
		}
		if err != nil {
			return err
		}
		rev, err := s.touch(ctx, tx, promptID)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, promptID, "draft_saved", rev)
	})
	return out, err
}

// Publish makes the draft the next version. ifMatch is the draft's revision
// and is required.
func (s *Store) Publish(ctx context.Context, by, promptID string, ifMatch int64) (Version, error) {
	var out Version
	err := s.db.Tx(ctx, "prompts.publish", func(tx *store.Tx) error {
		p, err := get(ctx, tx, promptID)
		if err != nil {
			return err
		}
		switch {
		case p.Draft == nil:
			return apperr.New(apperr.CodeConflict, "prompt %q has no draft to publish", promptID)
		case ifMatch == 0:
			return apperr.New(apperr.CodePreconditionRequired, "publishing needs the draft's revision")
		case ifMatch != p.Draft.Revision:
			return apperr.New(apperr.CodePrecondition, "the draft changed: revision %d, not %d", p.Draft.Revision, ifMatch)
		}
		number := 1
		if p.Latest != nil {
			number = p.Latest.Number + 1
		}
		now := tx.Now().UnixMicro()
		if _, err := tx.ExecContext(ctx, `UPDATE prompt_versions SET state = 'published', number = ?, revision = revision + 1,
			published_at = ?, published_by = ? WHERE id = ?`, number, now, by, p.Draft.ID); err != nil {
			return err
		}
		out = *p.Draft
		t := store.FromMicros(now)
		out.State, out.Number, out.Revision, out.PublishedAt, out.PublishedBy = Published, number, out.Revision+1, &t, by
		rev, err := s.touch(ctx, tx, promptID)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, promptID, "published", rev)
	})
	return out, err
}

// PublishBody publishes body as the next version without a draft, unless it
// equals the latest version: seeding and imports use it. It reports whether
// it published.
func (s *Store) PublishBody(ctx context.Context, by, promptID, body, notes string) (bool, error) {
	if err := checkBody(body); err != nil {
		return false, err
	}
	published := false
	err := s.db.Tx(ctx, "prompts.publish_body", func(tx *store.Tx) error {
		p, err := get(ctx, tx, promptID)
		if err != nil {
			return err
		}
		if p.Latest != nil && p.Latest.SHA256 == digest(body) {
			return nil
		}
		number := 1
		if p.Latest != nil {
			number = p.Latest.Number + 1
		}
		if _, err := s.insertPublished(ctx, tx, by, promptID, body, notes, number); err != nil {
			return err
		}
		rev, err := s.touch(ctx, tx, promptID)
		if err != nil {
			return err
		}
		published = true
		return s.record(ctx, tx, promptID, "published", rev)
	})
	return published, err
}

// DiscardDraft removes the draft. ifMatch is the draft's revision.
func (s *Store) DiscardDraft(ctx context.Context, by, promptID string, ifMatch int64) error {
	return s.db.Tx(ctx, "prompts.discard", func(tx *store.Tx) error {
		p, err := get(ctx, tx, promptID)
		if err != nil {
			return err
		}
		switch {
		case p.Draft == nil:
			return apperr.New(apperr.CodeNotFound, "prompt %q has no draft", promptID)
		case ifMatch != 0 && ifMatch != p.Draft.Revision:
			return apperr.New(apperr.CodePrecondition, "the draft changed: revision %d, not %d", p.Draft.Revision, ifMatch)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM prompt_versions WHERE id = ?`, p.Draft.ID); err != nil {
			return err
		}
		rev, err := s.touch(ctx, tx, promptID)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, promptID, "draft_discarded", rev)
	})
}

// Rollback publishes the body of an earlier version as the next version.
func (s *Store) Rollback(ctx context.Context, by, promptID, versionID string) (Version, error) {
	var out Version
	err := s.db.Tx(ctx, "prompts.rollback", func(tx *store.Tx) error {
		p, err := get(ctx, tx, promptID)
		if err != nil {
			return err
		}
		var from *Version
		for i := range p.Versions {
			if p.Versions[i].ID == versionID && p.Versions[i].State == Published {
				from = &p.Versions[i]
			}
		}
		if from == nil {
			return apperr.New(apperr.CodeNotFound, "prompt %q has no published version %q", promptID, versionID)
		}
		out, err = s.insertPublished(ctx, tx, by, promptID, from.Body, fmt.Sprintf("rolled back to version %d", from.Number), p.Latest.Number+1)
		if err != nil {
			return err
		}
		rev, err := s.touch(ctx, tx, promptID)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, promptID, "published", rev)
	})
	return out, err
}

// UpdateMeta changes a prompt's name and description. ifMatch is the
// prompt's revision and is required.
func (s *Store) UpdateMeta(ctx context.Context, by, id, name, description string, ifMatch int64) (Prompt, error) {
	var out Prompt
	err := s.db.Tx(ctx, "prompts.meta", func(tx *store.Tx) error {
		p, err := get(ctx, tx, id)
		if err != nil {
			return err
		}
		if ifMatch == 0 {
			return apperr.New(apperr.CodePreconditionRequired, "changing a prompt needs its revision")
		}
		if ifMatch != p.Revision {
			return apperr.New(apperr.CodePrecondition, "prompt %q changed: revision %d, not %d", id, p.Revision, ifMatch)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE prompts SET name = ?, description = ? WHERE id = ?`, name, description, id); err != nil {
			return err
		}
		rev, err := s.touch(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, id, changefeed.Updated, rev); err != nil {
			return err
		}
		out, err = get(ctx, tx, id)
		return err
	})
	return out, err
}
