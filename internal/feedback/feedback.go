// Package feedback keeps what operators say about conversations: a rating,
// labels and a comment on a conversation or one of its items, replies, and a
// state that moves from open to resolved once something was changed for it
// ("Feedback" in docs/console.md). `wisp feedback` reads it back to improve
// the prompts.
package feedback

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Ratings.
const (
	Good = "good"
	Bad  = "bad"
)

// States.
const (
	Open         = "open"
	Acknowledged = "acknowledged"
	Resolved     = "resolved"
	WontFix      = "wont_fix"
)

// States lists the states in their order.
var States = []string{Open, Acknowledged, Resolved, WontFix}

// MaxBody bounds a comment.
const MaxBody = 20 << 10

// Feedback is one comment, or a reply to one (Parent).
type Feedback struct {
	ID           string    `json:"id"`
	Conversation string    `json:"conversation"`
	Item         string    `json:"item,omitempty"`
	Parent       string    `json:"parent,omitempty"`
	Author       string    `json:"author"`
	Rating       string    `json:"rating,omitempty" enum:"good,bad,"`
	Labels       []string  `json:"labels"`
	Body         string    `json:"body"`
	State        string    `json:"state" enum:"open,acknowledged,resolved,wont_fix"`
	Resolution   string    `json:"resolution,omitempty"`
	Revision     int64     `json:"revision"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// New is a new comment or reply.
type New struct {
	Conversation string   `json:"conversation"`
	Item         string   `json:"item,omitempty"`
	Parent       string   `json:"parent,omitempty"`
	Rating       string   `json:"rating,omitempty" enum:"good,bad,"`
	Labels       []string `json:"labels,omitempty"`
	Body         string   `json:"body,omitempty"`
}

// Change moves a comment's state; nil fields are kept.
type Change struct {
	State      *string   `json:"state,omitempty" enum:"open,acknowledged,resolved,wont_fix"`
	Resolution *string   `json:"resolution,omitempty"`
	Labels     *[]string `json:"labels,omitempty"`
}

// Store reads and writes feedback.
type Store struct {
	db   *store.DB
	feed *changefeed.Recorder
}

// NewStore returns a Store; feed may be nil.
func NewStore(db *store.DB, feed *changefeed.Recorder) *Store { return &Store{db: db, feed: feed} }

var ids ulid.Generator

const cols = `id, conversation_id, item_id, parent_id, author, rating, labels, body, state, resolution, revision, created_at, updated_at`

func scan(scan func(...any) error) (Feedback, error) {
	var f Feedback
	var labels string
	var created, updated int64
	if err := scan(&f.ID, &f.Conversation, &f.Item, &f.Parent, &f.Author, &f.Rating, &labels, &f.Body, &f.State, &f.Resolution,
		&f.Revision, &created, &updated); err != nil {
		return f, err
	}
	f.CreatedAt, f.UpdatedAt = sqlitedb.FromMicros(created), sqlitedb.FromMicros(updated)
	if err := json.Unmarshal([]byte(labels), &f.Labels); err != nil {
		return f, fmt.Errorf("feedback %s: labels: %w", f.ID, err)
	}
	return f, nil
}

func cleanLabels(in []string) ([]string, error) {
	out := []string{}
	for _, l := range in {
		l = strings.TrimSpace(strings.ToLower(l))
		if l == "" || slices.Contains(out, l) {
			continue
		}
		if len(l) > 40 || strings.ContainsAny(l, ",\n") {
			return nil, apperr.New(apperr.CodeInvalid, "label %q: at most 40 characters, no commas", l)
		}
		out = append(out, l)
	}
	if len(out) > 20 {
		return nil, apperr.New(apperr.CodeInvalid, "at most 20 labels")
	}
	return out, nil
}

// Add stores a comment or a reply by author.
func (s *Store) Add(ctx context.Context, author string, n New) (Feedback, error) {
	labels, err := cleanLabels(n.Labels)
	if err != nil {
		return Feedback{}, err
	}
	switch {
	case n.Rating != "" && n.Rating != Good && n.Rating != Bad:
		return Feedback{}, apperr.New(apperr.CodeInvalid, "rating %q: use good or bad", n.Rating)
	case strings.TrimSpace(n.Body) == "" && n.Rating == "" && len(labels) == 0:
		return Feedback{}, apperr.New(apperr.CodeInvalid, "say something: a rating, a label or a comment")
	case len(n.Body) > MaxBody:
		return Feedback{}, apperr.New(apperr.CodeInvalid, "the comment is longer than %d bytes", MaxBody)
	}
	var out Feedback
	err = s.db.Tx(ctx, "feedback.add", func(tx *store.Tx) error {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM conversations WHERE id = ?`, n.Conversation).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.New(apperr.CodeNotFound, "conversation %q not found", n.Conversation)
		}
		if err != nil {
			return err
		}
		if n.Item != "" {
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM items WHERE id = ? AND conversation = ?`, n.Item, n.Conversation).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return apperr.New(apperr.CodeNotFound, "item %q is not in conversation %q", n.Item, n.Conversation)
			}
			if err != nil {
				return err
			}
		}
		if n.Parent != "" {
			p, err := get(ctx, tx, n.Parent)
			if err != nil {
				return err
			}
			if p.Conversation != n.Conversation || p.Parent != "" {
				return apperr.New(apperr.CodeInvalid, "a reply answers a comment of the same conversation, not a reply")
			}
		}
		now := tx.NowMicros()
		lb, _ := json.Marshal(labels)
		out = Feedback{ID: ids.New().String(), Conversation: n.Conversation, Item: n.Item, Parent: n.Parent, Author: author,
			Rating: n.Rating, Labels: labels, Body: n.Body, State: Open, Revision: 1,
			CreatedAt: sqlitedb.FromMicros(now), UpdatedAt: sqlitedb.FromMicros(now)}
		if _, err := tx.ExecContext(ctx, `INSERT INTO feedback (`+cols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'open', '', 1, ?, ?)`,
			out.ID, n.Conversation, n.Item, n.Parent, author, n.Rating, string(lb), n.Body, now, now); err != nil {
			return err
		}
		return s.record(ctx, tx, out.ID, changefeed.Created, 1)
	})
	return out, err
}

func get(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, id string) (Feedback, error) {
	f, err := scan(q.QueryRowContext(ctx, `SELECT `+cols+` FROM feedback WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return f, apperr.New(apperr.CodeNotFound, "feedback %q not found", id)
	}
	return f, err
}

// Get returns one comment.
func (s *Store) Get(ctx context.Context, id string) (Feedback, error) {
	return get(ctx, s.db.Read(), id)
}

// Update changes a comment's state, resolution or labels. ifMatch is its
// revision and is required.
func (s *Store) Update(ctx context.Context, id string, ifMatch int64, c Change) (Feedback, error) {
	if ifMatch == 0 {
		return Feedback{}, apperr.New(apperr.CodePreconditionRequired, "changing feedback needs its revision")
	}
	if c.State != nil && !slices.Contains(States, *c.State) {
		return Feedback{}, apperr.New(apperr.CodeInvalid, "state %q: use one of %s", *c.State, strings.Join(States, ", "))
	}
	var out Feedback
	err := s.db.Tx(ctx, "feedback.update", func(tx *store.Tx) error {
		f, err := get(ctx, tx, id)
		if err != nil {
			return err
		}
		if f.Revision != ifMatch {
			return apperr.New(apperr.CodePrecondition, "feedback %q changed: revision %d, not %d", id, f.Revision, ifMatch)
		}
		if c.State != nil {
			f.State = *c.State
		}
		if c.Resolution != nil {
			f.Resolution = *c.Resolution
		}
		if c.Labels != nil {
			if f.Labels, err = cleanLabels(*c.Labels); err != nil {
				return err
			}
		}
		now := tx.NowMicros()
		f.Revision++
		f.UpdatedAt = sqlitedb.FromMicros(now)
		lb, _ := json.Marshal(f.Labels)
		if _, err := tx.ExecContext(ctx, `UPDATE feedback SET state = ?, resolution = ?, labels = ?, revision = ?, updated_at = ? WHERE id = ?`,
			f.State, f.Resolution, string(lb), f.Revision, now, id); err != nil {
			return err
		}
		out = f
		return s.record(ctx, tx, id, changefeed.Updated, f.Revision)
	})
	return out, err
}

// Query selects comments, newest first.
type Query struct {
	Conversation string
	// State limits to one state; Open includes acknowledged ones when
	// Unresolved is set.
	State      string
	Unresolved bool
	// Before returns only comments with a smaller id (paging).
	Before string
	Limit  int
	// Operators limits to comments on these operators' conversations when
	// not nil (an empty list selects none).
	Operators []string
}

// List returns top-level comments matching q, newest first, without
// replies (Replies reads them).
func (s *Store) List(ctx context.Context, q Query) ([]Feedback, error) {
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	where, args := []string{"parent_id = ''"}, []any{}
	if q.Conversation != "" {
		where, args = append(where, "conversation_id = ?"), append(args, q.Conversation)
	}
	if q.State != "" {
		where, args = append(where, "state = ?"), append(args, q.State)
	}
	if q.Unresolved {
		where = append(where, "state IN ('open', 'acknowledged')")
	}
	if q.Before != "" {
		where, args = append(where, "id < ?"), append(args, q.Before)
	}
	if q.Operators != nil {
		if len(q.Operators) == 0 {
			return []Feedback{}, nil
		}
		where = append(where, "conversation_id IN (SELECT id FROM conversations WHERE operator IN ("+
			strings.TrimSuffix(strings.Repeat("?, ", len(q.Operators)), ", ")+"))")
		for _, o := range q.Operators {
			args = append(args, o)
		}
	}
	return s.query(ctx, `SELECT `+cols+` FROM feedback WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`,
		append(args, q.Limit)...)
}

// Replies returns the replies to a comment, oldest first.
func (s *Store) Replies(ctx context.Context, id string) ([]Feedback, error) {
	return s.query(ctx, `SELECT `+cols+` FROM feedback WHERE parent_id = ? ORDER BY id`, id)
}

func (s *Store) query(ctx context.Context, q string, args ...any) ([]Feedback, error) {
	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Feedback{}
	for rows.Next() {
		f, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) record(ctx context.Context, tx *store.Tx, id, action string, rev int64) error {
	if s.feed == nil {
		return nil
	}
	_, err := s.feed.Record(ctx, tx, changefeed.Change{Type: "feedback", ID: id, Action: action, Version: rev})
	return err
}
