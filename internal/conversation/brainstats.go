package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// BrainStats is what the brain did over a time: sessions by what started
// them, turns and their times, tools and their errors, and the problems.
type BrainStats struct {
	Since time.Time `json:"since"`
	// Sessions counts the sessions started, ByOrigin by what started them.
	Sessions int            `json:"sessions"`
	ByOrigin map[string]int `json:"by_origin"`
	// Wakes counts what woke sessions, by origin.
	Wakes map[string]int `json:"wakes"`
	// Turns, the failed ones, their cost and times (milliseconds).
	Turns      int     `json:"turns"`
	TurnErrors int     `json:"turn_errors"`
	CostUSD    float64 `json:"cost_usd"`
	TurnAvgMS  float64 `json:"turn_avg_ms"`
	TurnMaxMS  float64 `json:"turn_max_ms"`
	// Tools are the tools called, most used first.
	Tools    []ToolStat `json:"tools"`
	Notes    int        `json:"notes"`
	Workers  int        `json:"workers"`
	Problems int        `json:"problems"`
	Advice   int        `json:"advice"`
	// Recent are the latest problems and advice, newest first.
	Recent []Incident `json:"recent"`
	// Hours are the turns, cost and problems by hour, oldest first.
	Hours []HourStat `json:"hours"`
}

// ToolStat is one tool's calls.
type ToolStat struct {
	Name   string  `json:"name"`
	Calls  int     `json:"calls"`
	Errors int     `json:"errors"`
	AvgMS  float64 `json:"avg_ms" doc:"Over the calls that were timed"`
	MaxMS  float64 `json:"max_ms"`
}

// Incident is a problem or advice item.
type Incident struct {
	ID           string    `json:"id"`
	At           time.Time `json:"at"`
	Operator     string    `json:"operator"`
	Thread       string    `json:"thread"`
	Conversation string    `json:"conversation,omitempty"`
	Type         string    `json:"type"`
	Text         string    `json:"text"`
}

// HourStat is one hour's turns.
type HourStat struct {
	Hour     time.Time `json:"hour"`
	Turns    int       `json:"turns"`
	CostUSD  float64   `json:"cost_usd"`
	Problems int       `json:"problems"`
}

// StatsQuery selects the items BrainStatsFor reads.
type StatsQuery struct {
	Since time.Time
	// Operator limits to one operator, Operators to these when not nil.
	Operator  string
	Operators []string
	// Playground includes the playground's items.
	Playground bool
}

// BrainStatsFor sums up the brain's items q selects.
func BrainStatsFor(ctx context.Context, db *store.DB, q StatsQuery) (BrainStats, error) {
	out := BrainStats{Since: q.Since, ByOrigin: map[string]int{}, Wakes: map[string]int{}, Tools: []ToolStat{}, Recent: []Incident{}, Hours: []HourStat{}}
	where, args := []string{"i.ts >= ?"}, []any{q.Since.UnixMilli()}
	if q.Operator != "" {
		where, args = append(where, "i.trace = ?"), append(args, q.Operator)
	}
	if q.Operators != nil {
		if len(q.Operators) == 0 {
			return out, nil
		}
		where = append(where, "i.trace IN ("+strings.TrimSuffix(strings.Repeat("?, ", len(q.Operators)), ", ")+")")
		for _, o := range q.Operators {
			args = append(args, o)
		}
	}
	if !q.Playground {
		where = append(where, "COALESCE(c.playground, 0) = 0")
	}
	from := " FROM items i LEFT JOIN conversations c ON c.id = i.conversation WHERE " + strings.Join(where, " AND ")
	query := func(sel, extra string, scan func(*sql.Rows) error) error {
		rows, err := db.Read().QueryContext(ctx, "SELECT "+sel+from+" "+extra, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	counted := func(typ, key string, into map[string]int) error {
		return query("COALESCE(json_extract(i.data, '"+key+"'), ''), count(*)", "AND i.type = '"+typ+"' GROUP BY 1", func(r *sql.Rows) error {
			var k string
			var n int
			if err := r.Scan(&k, &n); err != nil {
				return err
			}
			into[k] = n
			return nil
		})
	}
	if err := counted("brain.session", "$.origin", out.ByOrigin); err != nil {
		return out, err
	}
	for _, n := range out.ByOrigin {
		out.Sessions += n
	}
	if err := counted("brain.wake", "$.origin", out.Wakes); err != nil {
		return out, err
	}
	err := query(`count(*), COALESCE(sum(json_extract(i.data, '$.error') != ''), 0), COALESCE(sum(json_extract(i.data, '$.result.cost_usd')), 0),
		COALESCE(avg(json_extract(i.data, '$.result.duration')), 0), COALESCE(max(json_extract(i.data, '$.result.duration')), 0)`,
		"AND i.type = 'brain.turn_end'", func(r *sql.Rows) error {
			var avg, maxNS float64
			if err := r.Scan(&out.Turns, &out.TurnErrors, &out.CostUSD, &avg, &maxNS); err != nil {
				return err
			}
			out.TurnAvgMS, out.TurnMaxMS = avg/1e6, maxNS/1e6
			return nil
		})
	if err != nil {
		return out, err
	}
	err = query(`json_extract(i.data, '$.name'), count(*), COALESCE(sum(json_extract(i.data, '$.is_error')), 0),
		COALESCE(avg(json_extract(i.data, '$.duration_ms')), 0), COALESCE(max(json_extract(i.data, '$.duration_ms')), 0)`,
		"AND i.type = 'brain.tool_call' GROUP BY 1 ORDER BY 2 DESC LIMIT 100", func(r *sql.Rows) error {
			var t ToolStat
			var name sql.NullString
			if err := r.Scan(&name, &t.Calls, &t.Errors, &t.AvgMS, &t.MaxMS); err != nil {
				return err
			}
			t.Name = name.String
			out.Tools = append(out.Tools, t)
			return nil
		})
	if err != nil {
		return out, err
	}
	err = query(`COALESCE(sum(i.type = 'brain.note' AND json_extract(i.data, '$.ID') IS NOT NULL), 0),
		COALESCE(sum(i.type = 'brain.worker' AND json_extract(i.data, '$.event') = 'started'), 0),
		COALESCE(sum(i.type = 'brain.problem'), 0), COALESCE(sum(i.type = 'brain.advice'), 0)`,
		"AND i.type IN ('brain.note', 'brain.worker', 'brain.problem', 'brain.advice')", func(r *sql.Rows) error {
			return r.Scan(&out.Notes, &out.Workers, &out.Problems, &out.Advice)
		})
	if err != nil {
		return out, err
	}
	err = query("i.id, i.ts, i.trace, i.thread, i.conversation, i.type, i.data",
		"AND i.type IN ('brain.problem', 'brain.advice') ORDER BY i.id DESC LIMIT 20", func(r *sql.Rows) error {
			var in Incident
			var ts int64
			var data string
			if err := r.Scan(&in.ID, &ts, &in.Operator, &in.Thread, &in.Conversation, &in.Type, &data); err != nil {
				return err
			}
			in.At = time.UnixMilli(ts).UTC()
			in.Text = incidentText(in.Type, data)
			out.Recent = append(out.Recent, in)
			return nil
		})
	if err != nil {
		return out, err
	}
	err = query(`i.ts / 3600000, COALESCE(sum(i.type = 'brain.turn_end'), 0),
		COALESCE(sum(CASE WHEN i.type = 'brain.turn_end' THEN json_extract(i.data, '$.result.cost_usd') END), 0),
		COALESCE(sum(i.type = 'brain.problem'), 0)`,
		"AND i.type IN ('brain.turn_end', 'brain.problem') GROUP BY 1 ORDER BY 1", func(r *sql.Rows) error {
			var h HourStat
			var hour int64
			if err := r.Scan(&hour, &h.Turns, &h.CostUSD, &h.Problems); err != nil {
				return err
			}
			h.Hour = time.UnixMilli(hour * 3600000).UTC()
			out.Hours = append(out.Hours, h)
			return nil
		})
	return out, err
}

// incidentText is what a problem or advice item says.
func incidentText(typ, data string) string {
	var d struct {
		Error   string `json:"error"`
		Refused string `json:"refused"`
		Tool    string `json:"tool"`
		Problem string `json:"problem"`
		Advice  string `json:"advice"`
	}
	_ = json.Unmarshal([]byte(data), &d)
	switch {
	case typ == "brain.advice" && d.Advice != "":
		return d.Problem + " → " + d.Advice
	case typ == "brain.advice":
		return d.Problem + " (no advice: " + d.Error + ")"
	case d.Refused != "":
		return d.Tool + " refused: " + d.Refused
	default:
		return d.Error
	}
}
