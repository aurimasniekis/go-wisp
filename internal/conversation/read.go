package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Conversation is a stored conversation.
type Conversation struct {
	ID         string     `json:"id"`
	Operator   string     `json:"operator"`
	Origin     string     `json:"origin" enum:"operator,call,brain,event,api"`
	Source     string     `json:"source,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	LastAt     time.Time  `json:"last_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	Follows    string     `json:"follows,omitempty"`
	Live       bool       `json:"live"`
	Playground bool       `json:"playground"`
	Summary    Summary    `json:"summary"`
	// Feedback counts the open comments on it.
	Feedback int `json:"feedback"`
}

// Query selects conversations, newest first.
type Query struct {
	Operator, Source, Origin string
	// Open limits to open (true) or ended (false) ones.
	Open *bool
	// Problems limits to conversations with problems.
	Problems bool
	// WithFeedback limits to conversations with open feedback.
	WithFeedback bool
	Playground   *bool
	// Operators limits to these operators' conversations when not nil (an
	// empty list selects none).
	Operators []string
	// Before returns only conversations started before this id (paging).
	Before string
	Limit  int
}

const cols = `c.id, c.operator, c.origin, c.source, c.started_at, c.last_at, c.ended_at, c.follows, c.live, c.playground, c.summary,
	(SELECT COUNT(*) FROM feedback f WHERE f.conversation_id = c.id AND f.parent_id = '' AND f.state IN ('open', 'acknowledged'))`

func scanConv(scan func(...any) error) (Conversation, error) {
	var c Conversation
	var started, last int64
	var ended sql.NullInt64
	var sum string
	if err := scan(&c.ID, &c.Operator, &c.Origin, &c.Source, &started, &last, &ended, &c.Follows, &c.Live, &c.Playground, &sum, &c.Feedback); err != nil {
		return c, err
	}
	c.StartedAt, c.LastAt = sqlitedb.FromMicros(started), sqlitedb.FromMicros(last)
	if ended.Valid {
		t := sqlitedb.FromMicros(ended.Int64)
		c.EndedAt = &t
	}
	_ = json.Unmarshal([]byte(sum), &c.Summary) // a bad summary reads as empty
	return c, nil
}

// List returns the conversations q selects.
func List(ctx context.Context, db *store.DB, q Query) ([]Conversation, error) {
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 50
	}
	where, args := []string{"1 = 1"}, []any{}
	add := func(cond string, v ...any) { where, args = append(where, cond), append(args, v...) }
	if q.Operator != "" {
		add("c.operator = ?", q.Operator)
	}
	if q.Operators != nil {
		if len(q.Operators) == 0 {
			return []Conversation{}, nil
		}
		ph := strings.TrimSuffix(strings.Repeat("?, ", len(q.Operators)), ", ")
		args2 := make([]any, len(q.Operators))
		for i, o := range q.Operators {
			args2[i] = o
		}
		add("c.operator IN ("+ph+")", args2...)
	}
	if q.Source != "" {
		add("c.source = ?", q.Source)
	}
	if q.Origin != "" {
		add("c.origin = ?", q.Origin)
	}
	if q.Open != nil {
		if *q.Open {
			add("c.ended_at IS NULL")
		} else {
			add("c.ended_at IS NOT NULL")
		}
	}
	if q.Playground != nil {
		add("c.playground = ?", *q.Playground)
	}
	if q.Problems {
		add("json_extract(c.summary, '$.problems') > 0")
	}
	if q.WithFeedback {
		add("EXISTS (SELECT 1 FROM feedback f WHERE f.conversation_id = c.id AND f.parent_id = '' AND f.state IN ('open', 'acknowledged'))")
	}
	if q.Before != "" {
		add("c.id < ?", q.Before)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT `+cols+` FROM conversations c WHERE `+strings.Join(where, " AND ")+
		` ORDER BY c.id DESC LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		c, err := scanConv(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Get returns one conversation.
func Get(ctx context.Context, db *store.DB, id string) (Conversation, error) {
	c, err := scanConv(db.Read().QueryRowContext(ctx, `SELECT `+cols+` FROM conversations c WHERE c.id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return c, apperr.New(apperr.CodeNotFound, "conversation %q not found", id)
	}
	return c, err
}
