package brain

import (
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestStuck: a session can't finish as failed before asking the advisor;
// stuck runs the advisor (Opus, every tool denied) on the job, the record
// and the services' tools, withdraws the turn's unsent notes and returns
// the advice; the session then does the job another way.
func TestStuck(t *testing.T) {
	r := newRig(t, Config{MCP: []string{"Spaceman"}, ServiceTools: func() map[string][]string {
		return map[string][]string{"Spaceman": {"create_task", "send_message"}}
	}})
	r.eng.answers = map[string]string{"<problem>": "They asked you to tell the go-x space: create_task there."}
	var advice, refused string
	r.on("clean up branches", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "I couldn't: GitHub isn't logged in."})
		refused = call("brain", "finish", map[string]any{"summary": "blocked", "outcome": "failed"})
		advice = call("brain", "stuck", map[string]any{"problem": "gh is not logged in", "tried": "a worker with gh"})
		call("brain", "note", map[string]any{"kind": "tell", "text": "Asked the go-x space to clean up its branches."})
		call("brain", "finish", map[string]any{"summary": "handed to go-x"})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "tell the go-x space to clean up branches"})

	if !strings.Contains(refused, "call stuck") {
		t.Errorf("finish as failed was not refused: %q", refused)
	}
	if !strings.Contains(advice, "create_task there") || !strings.Contains(advice, "withdrawn") {
		t.Errorf("advice %q", advice)
	}
	if n := r.Notes(); len(n) != 1 || !strings.Contains(n[0].Text, "Asked the go-x space") {
		t.Errorf("notes %+v", n)
	}
	var spec StartSpec
	for _, st := range r.eng.starts {
		if strings.Contains(st.Thread, "-advice-") {
			spec = st
		}
	}
	if spec.Model != DefaultAdvisorModel || !slices.Contains(spec.Deny, "mcp__Spaceman") || !slices.Contains(spec.Deny, "Bash") || len(spec.Servers) != 0 {
		t.Errorf("advisor spec %+v", spec)
	}
	env := r.eng.turns[spec.Thread][0]
	for _, want := range []string{"tell the go-x space to clean up branches", "note tell: I couldn't", "<problem>gh is not logged in</problem>", "Spaceman: create_task, send_message"} {
		if !strings.Contains(env, want) {
			t.Errorf("advisor envelope lacks %q:\n%s", want, env)
		}
	}
	items := r.of("brain.advice")
	if len(items) != 1 {
		t.Fatalf("advice items %d", len(items))
	}
	if d := items[0].Data.(map[string]any); d["advice"] == nil || len(d["withdrawn"].([]string)) != 1 {
		t.Errorf("advice item %+v", d)
	}
	if s := r.session(t, "J1"); s.State != StateDone {
		t.Errorf("session %+v", s)
	}
}

// TestStuckLimit: a session gets advice MaxAdvice times, then decides.
func TestStuckLimit(t *testing.T) {
	r := newRig(t, Config{})
	r.eng.answers = map[string]string{"<problem>": "Try again."}
	var outs []string
	r.on("do it", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		for range MaxAdvice + 1 {
			outs = append(outs, call("brain", "stuck", map[string]any{"problem": "it fails"}))
		}
		call("brain", "note", map[string]any{"kind": "tell", "text": "It didn't work."})
		if out := call("brain", "finish", map[string]any{"summary": "failed", "outcome": "failed"}); strings.HasPrefix(out, "ERROR") {
			t.Errorf("finish after advice: %s", out)
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "do it"})
	if len(outs) != MaxAdvice+1 || !strings.HasPrefix(outs[MaxAdvice], "ERROR") || strings.HasPrefix(outs[0], "ERROR") {
		t.Errorf("stuck outputs %q", outs)
	}
}
