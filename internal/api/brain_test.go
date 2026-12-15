package api_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func TestBrainSessions(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	items := trace.NewDBSink(c.db, nil)
	at := time.Now().Add(-time.Hour)
	emit := func(op, thread, typ string, data map[string]any) {
		at = at.Add(time.Second)
		items.Emit(trace.Item{ID: trace.NewID(at), TS: at, Trace: op, Thread: thread, Type: typ, Actor: trace.Actor{Kind: trace.ActorBrain}, Data: data})
	}
	emit("me", "th-1", "brain.session", map[string]any{"purpose": "remind about the parcel", "origin": "front", "model": "sonnet"})
	emit("me", "th-1", "brain.turn_end", map[string]any{"result": map[string]any{"cost_usd": 0.02}})
	emit("me", "th-1", "brain.turn_end", map[string]any{"result": map[string]any{"cost_usd": 0.03}})
	emit("me", "th-1", "brain.end", map[string]any{"summary": "reminded", "turns": 2, "cost_usd": 0.05})
	emit("me", "th-2", "brain.session", map[string]any{"purpose": "morning brief", "origin": "routine", "routine": "morning"})
	emit("me", "th-2", "brain.problem", map[string]any{"error": "MCP servers did not connect"})
	emit("other", "th-3", "brain.session", map[string]any{"purpose": "someone else's", "origin": "api"})
	items.Close()

	st, _, l := c.do("GET", "/brain/sessions?operator=me", nil)
	if st != 200 {
		t.Fatalf("sessions: %d %v", st, l)
	}
	got := l["items"].([]any)
	if len(got) != 2 {
		t.Fatalf("sessions: %v", got)
	}
	open, done := got[0].(map[string]any), got[1].(map[string]any)
	if open["thread"] != "th-2" || open["ended_at"] != nil || open["problems"] != 1.0 || open["routine"] != "morning" {
		t.Errorf("the open session: %v", open)
	}
	if done["thread"] != "th-1" || done["ended_at"] == nil || done["summary"] != "reminded" || done["turns"] != 2.0 || done["cost_usd"] != 0.05 ||
		done["purpose"] != "remind about the parcel" || done["model"] != "sonnet" {
		t.Errorf("the ended session: %v", done)
	}
	// The times are the items' (kept in milliseconds), not 1970.
	start := at.Add(-6 * time.Second).UTC().Truncate(time.Millisecond)
	if got, _ := time.Parse(time.RFC3339Nano, done["started_at"].(string)); !got.Equal(start) {
		t.Errorf("started_at %v, want %v", done["started_at"], start)
	}
	if got, _ := time.Parse(time.RFC3339Nano, done["ended_at"].(string)); !got.Equal(start.Add(3 * time.Second)) {
		t.Errorf("ended_at %v", done["ended_at"])
	}
	if _, _, l := c.do("GET", "/brain/sessions?state=open", nil); len(l["items"].([]any)) != 2 {
		t.Errorf("open sessions: %v", l)
	}
	if _, _, l := c.do("GET", "/brain/sessions?limit=1", nil); l["next_before"] == nil || len(l["items"].([]any)) != 1 {
		t.Errorf("a page: %v", l)
	} else if _, _, l2 := c.do("GET", "/brain/sessions?limit=5&before="+l["next_before"].(string), nil); len(l2["items"].([]any)) != 2 {
		t.Errorf("the next page: %v", l2)
	}

	// An operator account sees its operator's sessions only, and no live brains here.
	acc, err := c.sign.Accounts.Create(ctx, "olive", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, acc.ID, "operator", []string{"other"}); err != nil {
		t.Fatal(err)
	}
	_ = c.sign.Grants(ctx)
	tok, _ := c.sign.IssueToken(ctx, acc.ID, "olive", nil, 0)
	o := *c
	o.token = tok
	if st, _, l := o.do("GET", "/brain/sessions", nil); st != 200 || len(l["items"].([]any)) != 1 || l["items"].([]any)[0].(map[string]any)["thread"] != "th-3" {
		t.Errorf("operator account: %d %v", st, l)
	}
	if st, _, l := o.do("GET", "/brain/live", nil); st != 200 || len(l["items"].([]any)) != 0 {
		t.Errorf("live brains: %d %v", st, l)
	}
	if st, _, _ := o.do("POST", "/brain/wake", map[string]any{"operator": "me", "text": "x"}); st != 403 {
		t.Errorf("an operator account waking a brain: %d", st)
	}

	// One session with its items; another operator's is not found for this account.
	if st, _, l := c.do("GET", "/brain/sessions/th-1", nil); st != 200 || l["session"].(map[string]any)["thread"] != "th-1" || len(l["items"].([]any)) == 0 {
		t.Errorf("a session: %d %v", st, l)
	}
	if st, _, _ := o.do("GET", "/brain/sessions/th-1", nil); st != 404 {
		t.Errorf("another operator's session: %d", st)
	}
	if st, _, _ := c.do("GET", "/brain/sessions/nope", nil); st != 404 {
		t.Errorf("no such session: %d", st)
	}
	// The stats count sessions by origin, over the operators the account sees.
	if st, _, l := c.do("GET", "/brain/stats?hours=720", nil); st != 200 || l["sessions"] != 3.0 || l["problems"] != 1.0 {
		t.Errorf("stats: %d %v", st, l)
	}
	if st, _, l := o.do("GET", "/brain/stats?hours=720", nil); st != 200 || l["sessions"] != 1.0 || l["by_origin"].(map[string]any)["api"] != 1.0 {
		t.Errorf("an operator account's stats: %d %v", st, l)
	}
}
