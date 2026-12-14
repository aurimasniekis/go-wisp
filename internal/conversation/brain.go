package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// BrainSession is a brain session as its items tell it: from brain.session
// to brain.end, live or long over, real or in the playground.
type BrainSession struct {
	Thread       string     `json:"thread"`
	Operator     string     `json:"operator"`
	Conversation string     `json:"conversation,omitempty"`
	Playground   bool       `json:"playground"`
	Purpose      string     `json:"purpose"`
	Origin       string     `json:"origin"`
	Ability      string     `json:"ability,omitempty"`
	Routine      string     `json:"routine,omitempty"`
	Model        string     `json:"model,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	Summary      string     `json:"summary,omitempty"`
	Turns        int        `json:"turns"`
	CostUSD      float64    `json:"cost_usd"`
	Problems     int        `json:"problems"`
}

// BrainQuery selects brain sessions, newest first.
type BrainQuery struct {
	Operator string
	// Operators limits to these operators when not nil (an empty list
	// selects none).
	Operators  []string
	Playground *bool
	// Open limits to sessions without an end (true) or with one (false).
	Open *bool
	// Before returns only sessions started before this one (its thread's
	// brain.session item id, the page's next_before).
	Before string
	Limit  int
}

// BrainSessions returns the sessions q selects, with the item id each
// started with (for paging).
func BrainSessions(ctx context.Context, db *store.DB, q BrainQuery) ([]BrainSession, string, error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	where, args := []string{"s.type = 'brain.session'"}, []any{}
	add := func(cond string, v ...any) { where, args = append(where, cond), append(args, v...) }
	if q.Operator != "" {
		add("s.trace = ?", q.Operator)
	}
	if q.Operators != nil {
		if len(q.Operators) == 0 {
			return []BrainSession{}, "", nil
		}
		in := make([]any, len(q.Operators))
		for i, o := range q.Operators {
			in[i] = o
		}
		add("s.trace IN ("+strings.TrimSuffix(strings.Repeat("?, ", len(in)), ", ")+")", in...)
	}
	if q.Playground != nil {
		add("COALESCE(c.playground, 0) = ?", *q.Playground)
	}
	if q.Open != nil {
		if *q.Open {
			add("e.id IS NULL")
		} else {
			add("e.id IS NOT NULL")
		}
	}
	if q.Before != "" {
		add("s.id < ?", q.Before)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT s.id, s.ts, s.trace, s.thread, s.conversation, s.data, COALESCE(c.playground, 0), e.ts, e.data,
		(SELECT count(*) FROM items t WHERE t.thread = s.thread AND t.type = 'brain.turn_end'),
		(SELECT COALESCE(sum(json_extract(t.data, '$.result.cost_usd')), 0) FROM items t WHERE t.thread = s.thread AND t.type = 'brain.turn_end'),
		(SELECT count(*) FROM items p WHERE p.thread = s.thread AND p.type = 'brain.problem')
		FROM items s
		LEFT JOIN items e ON e.thread = s.thread AND e.type = 'brain.end'
		LEFT JOIN conversations c ON c.id = s.conversation
		WHERE `+strings.Join(where, " AND ")+` ORDER BY s.id DESC LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out, last := []BrainSession{}, ""
	for rows.Next() {
		var b BrainSession
		var id, start, end string
		var started int64
		var ended sql.NullInt64
		var endData sql.NullString
		if err := rows.Scan(&id, &started, &b.Operator, &b.Thread, &b.Conversation, &start, &b.Playground, &ended, &endData,
			&b.Turns, &b.CostUSD, &b.Problems); err != nil {
			return nil, "", err
		}
		var sd struct {
			Purpose, Origin, Ability, Routine, Model string
		}
		_ = json.Unmarshal([]byte(start), &sd) // a bad item reads as empty
		b.Purpose, b.Origin, b.Ability, b.Routine, b.Model = sd.Purpose, sd.Origin, sd.Ability, sd.Routine, sd.Model
		b.StartedAt = sqlitedb.FromMicros(started)
		if ended.Valid {
			t := sqlitedb.FromMicros(ended.Int64)
			b.EndedAt = &t
			end = endData.String
			var ed struct {
				Summary string  `json:"summary"`
				CostUSD float64 `json:"cost_usd"`
			}
			_ = json.Unmarshal([]byte(end), &ed)
			b.Summary = ed.Summary
			if ed.CostUSD > 0 {
				b.CostUSD = ed.CostUSD
			}
		}
		out = append(out, b)
		last = id
	}
	if len(out) < q.Limit {
		last = ""
	}
	return out, last, rows.Err()
}
