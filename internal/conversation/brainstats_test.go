package conversation_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// TestBrainStatsAndSessions: a session's counts and times, its end only
// while no later wake reopened it, and the stats over the items.
func TestBrainStatsAndSessions(t *testing.T) {
	db := open(t)
	put := func(at time.Duration, typ, thread string, data any) {
		t.Helper()
		ts := t0.Add(at)
		if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(ts), TS: ts, Trace: "me", Type: typ, Thread: thread,
			Actor: trace.Actor{Kind: trace.ActorBrain}, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	put(0, "brain.session", "J1", map[string]any{"purpose": "lunch menu", "origin": "front"})
	put(time.Second, "brain.wake", "J1", map[string]any{"origin": "front"})
	put(2*time.Second, "brain.tool_call", "J1", map[string]any{"name": "mcp__Orbit__find_items", "duration_ms": 120.0})
	put(3*time.Second, "brain.tool_call", "J1", map[string]any{"name": "mcp__Orbit__find_items", "is_error": true, "duration_ms": 80.0})
	put(4*time.Second, "brain.note", "J1", map[string]any{"ID": "n-1", "Kind": "tell", "Text": "Cepelinai."})
	put(5*time.Second, "brain.turn_end", "J1", map[string]any{"error": "", "result": map[string]any{"cost_usd": 0.25, "duration": 4e9}})
	put(6*time.Second, "brain.problem", "J1", map[string]any{"tool": "finish", "refused": "say something first"})
	put(7*time.Second, "brain.end", "J1", map[string]any{"summary": "told", "outcome": "done"})
	put(8*time.Second, "brain.session", "J2", map[string]any{"purpose": "morning brief", "origin": "routine", "routine": "brief"})
	put(9*time.Second, "brain.turn_end", "J2", map[string]any{"error": "API overloaded", "result": map[string]any{"cost_usd": 0.05, "duration": 2e9}})
	put(10*time.Second, "brain.end", "J2", map[string]any{"summary": "gave up", "outcome": "failed"})
	put(11*time.Second, "brain.wake", "J2", map[string]any{"origin": "api"}) // reopened

	ss, _, err := conversation.BrainSessions(t.Context(), db, conversation.BrainQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 {
		t.Fatalf("sessions %+v", ss)
	}
	j2, j1 := ss[0], ss[1]
	if j1.EndedAt == nil || j1.Outcome != "done" || j1.Tools != 2 || j1.ToolErrors != 1 || j1.Notes != 1 || j1.TurnMS != 4000 || j1.Problems != 1 || j1.CostUSD != 0.25 {
		t.Errorf("J1 %+v", j1)
	}
	if j2.EndedAt != nil {
		t.Errorf("J2 was reopened by a wake but reads ended: %+v", j2)
	}
	if one, _, _ := conversation.BrainSessions(t.Context(), db, conversation.BrainQuery{Thread: "J1"}); len(one) != 1 || one[0].Thread != "J1" {
		t.Errorf("by thread %+v", one)
	}
	if rs, _, _ := conversation.BrainSessions(t.Context(), db, conversation.BrainQuery{Origin: "routine"}); len(rs) != 1 || rs[0].Thread != "J2" {
		t.Errorf("by origin %+v", rs)
	}
	if ps, _, _ := conversation.BrainSessions(t.Context(), db, conversation.BrainQuery{Problems: true}); len(ps) != 1 || ps[0].Thread != "J1" {
		t.Errorf("with problems %+v", ps)
	}

	st, err := conversation.BrainStatsFor(t.Context(), db, conversation.StatsQuery{Since: t0.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if st.Sessions != 2 || st.ByOrigin["front"] != 1 || st.ByOrigin["routine"] != 1 || st.Wakes["api"] != 1 {
		t.Errorf("sessions %d %v wakes %v", st.Sessions, st.ByOrigin, st.Wakes)
	}
	if st.Turns != 2 || st.TurnErrors != 1 || st.CostUSD != 0.3 || st.TurnAvgMS != 3000 || st.TurnMaxMS != 4000 {
		t.Errorf("turns %+v", st)
	}
	if len(st.Tools) != 1 || st.Tools[0].Calls != 2 || st.Tools[0].Errors != 1 || st.Tools[0].AvgMS != 100 || st.Tools[0].MaxMS != 120 {
		t.Errorf("tools %+v", st.Tools)
	}
	if st.Notes != 1 || st.Problems != 1 || len(st.Recent) != 1 || st.Recent[0].Text != "finish refused: say something first" {
		t.Errorf("notes %d problems %d recent %+v", st.Notes, st.Problems, st.Recent)
	}
	if len(st.Hours) != 1 || st.Hours[0].Turns != 2 || st.Hours[0].Problems != 1 {
		t.Errorf("hours %+v", st.Hours)
	}
}
