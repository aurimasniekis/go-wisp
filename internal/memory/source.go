package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/dreamer"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// SourceName names the evidence of the operator's conversations.
const SourceName = "chat"

// RememberType is the item a brain session writes with its remember tool.
const RememberType = "brain.remember"

// Source is a dreamer.Source over one operator's items, in id order; the
// cursor is the last item id read. The playground's conversations are left
// out.
type Source struct {
	DB       *store.DB
	Operator string
	// Settle leaves out items younger than this; none when not positive.
	Settle time.Duration
	Now    func() time.Time
}

// Name implements dreamer.Source.
func (s *Source) Name() string { return SourceName }

// evidenceQuery reads the items a dream learns from: what the operator said,
// what their assistant said or handed over, and what the brain asked to
// remember. Not tool calls, envelopes or thinking.
const evidenceQuery = `SELECT i.id, i.ts, i.type, i.source, i.conversation, i.data FROM items i
	JOIN conversations c ON c.id = i.conversation AND c.playground = 0
	WHERE i.trace = ? AND i.id > ? AND i.ts <= ? AND i.type IN ('operator.message', 'front.block', '` + RememberType + `')
	ORDER BY i.id LIMIT ?`

const pageSize = 200

type row struct {
	id, typ, source, conv, data string
	ts                          int64
}

// Next implements dreamer.Source.
func (s *Source) Next(ctx context.Context, cursor []byte, budget int64) ([]dreamer.Evidence, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	after := string(cursor)
	until := int64(1<<62 - 1)
	if s.Settle > 0 {
		now := time.Now
		if s.Now != nil {
			now = s.Now
		}
		until = now().Add(-s.Settle).UnixMilli()
	}
	var out []dreamer.Evidence
	var used int64
	for {
		rows, err := s.page(ctx, after, until)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			ev, ok := evidence(r.id, time.UnixMilli(r.ts), r.typ, r.source, r.conv, r.data)
			if !ok {
				after = r.id
				continue
			}
			size := int64(len(ev.Text))
			if used+size > budget {
				if len(out) > 0 {
					return out, []byte(after), nil
				}
				ev.Text = cut(ev.Text, budget)
				size = int64(len(ev.Text))
			}
			out = append(out, ev)
			used += size
			after = r.id
			if used >= budget {
				return out, []byte(after), nil
			}
		}
		if len(rows) < pageSize {
			break
		}
	}
	if after == string(cursor) {
		return out, cursor, nil
	}
	return out, []byte(after), nil
}

// page reads the next page of candidate items after the id after.
func (s *Source) page(ctx context.Context, after string, until int64) ([]row, error) {
	rows, err := s.DB.Read().QueryContext(ctx, evidenceQuery, s.Operator, after, until, pageSize)
	if err != nil {
		return nil, fmt.Errorf("memory: evidence: %w", err)
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.ts, &r.typ, &r.source, &r.conv, &r.data); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// cut shortens s to at most n bytes at a rune boundary.
func cut(s string, n int64) string {
	if int64(len(s)) <= n {
		return s
	}
	for n > 0 && n < int64(len(s)) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// evidence turns an item into evidence, ok false for one with nothing to
// learn from.
func evidence(id string, at time.Time, typ, source, conv, data string) (dreamer.Evidence, bool) {
	var d struct {
		Text string `json:"text"`
		Kind string `json:"kind"`
		Copy bool   `json:"copy"` // a question that a version up to 0.2.0 asked in a second place
	}
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return dreamer.Evidence{}, false
	}
	text := strings.TrimSpace(d.Text)
	if text == "" || d.Copy {
		return dreamer.Evidence{}, false
	}
	ev := dreamer.Evidence{ID: id, Source: SourceName, At: at, Meta: map[string]string{"conversation": conv}}
	if source != "" {
		ev.Meta["source"] = source
	}
	switch typ {
	case "operator.message":
		ev.Kind, ev.Text = "operator", "The operator said: "+text
	case "front.block":
		switch d.Kind {
		case "reply", "send":
			ev.Kind, ev.Text = "assistant", "The assistant said: "+text
		case "call":
			ev.Kind, ev.Text = "assistant", "The assistant called and opened with: "+text
		case "task":
			ev.Kind, ev.Text = "task", "The assistant handed work to the brain: "+text
		default:
			return dreamer.Evidence{}, false
		}
	case RememberType:
		ev.Kind, ev.Text = "remember", "Worth remembering (from the brain): "+text
	default:
		return dreamer.Evidence{}, false
	}
	return ev, true
}

// Pending returns when the operator's newest evidence item since since was
// written, and how many there are.
func Pending(ctx context.Context, db *store.DB, operator string, since time.Time) (time.Time, int, error) {
	var last sql.NullInt64
	var n int
	err := db.Read().QueryRowContext(ctx, `SELECT max(i.ts), count(*) FROM items i
		JOIN conversations c ON c.id = i.conversation AND c.playground = 0
		WHERE i.trace = ? AND i.ts > ? AND i.type IN ('operator.message', 'front.block', '`+RememberType+`')`,
		operator, since.UnixMilli()).Scan(&last, &n)
	if err != nil || !last.Valid {
		return time.Time{}, 0, err
	}
	return time.UnixMilli(last.Int64), n, nil
}
