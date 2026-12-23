package brain

import (
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// TestCallsAreWrittenAsTheyEnd: a call's item is there before the turn goes on,
// so before what it leads to; one without a result comes at the turn's end.
func TestCallsAreWrittenAsTheyEnd(t *testing.T) {
	r := newRig(t, Config{})
	r.eng.cutCall = "Bash"
	r.on("buy milk", func(t *testing.T, _ int, _ string, call callTool) {
		call("brain", "list_mine", nil)
		if n := len(r.of("brain.tool_call")); n != 1 {
			t.Errorf("%d calls written while the turn runs, want 1", n)
		}
		say(call, "Bought.")
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "buy milk"})
	calls := r.of("brain.tool_call")
	if len(calls) != 3 {
		t.Fatalf("%d calls, want 3", len(calls))
	}
	turn := r.of("brain.turn")[0].ID
	for i, it := range calls {
		if cut, _ := data(t, it)["unfinished"].(bool); cut != (i == 2) || it.Span != turn || it.Thread != "J1" {
			t.Errorf("call %d = %+v", i, it)
		}
	}
	var order []string
	for _, it := range r.items.Items() {
		switch it.Type {
		case "brain.tool_call", "brain.note", "brain.turn_end", "brain.end":
			order = append(order, it.Type)
		}
	}
	want := []string{"brain.tool_call", "brain.note", "brain.tool_call", "brain.tool_call", "brain.turn_end", "brain.end"}
	if !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
	if n := len(r.of("brain.paused")); n != 0 {
		t.Errorf("a session that is done rests: %d items", n)
	}
}

// waits returns the waits_for of the last item of the type.
func waits(t *testing.T, r *rig, typ string) []string {
	t.Helper()
	its := r.of(typ)
	if len(its) == 0 {
		t.Fatalf("no %s", typ)
	}
	return waitsOf(t, its[len(its)-1])
}

func waitsOf(t *testing.T, it trace.Item) []string {
	t.Helper()
	var out []string
	list, _ := data(t, it)["waits_for"].([]any)
	for _, w := range list {
		out = append(out, w.(string))
	}
	return out
}

// TestPausedSaysWhatItWaitsFor: a session that rests says what wakes it, always
// in the same order, and says it again after a restart.
func TestPausedSaysWhatItWaitsFor(t *testing.T) {
	for name, tc := range map[string]struct {
		calls func(call callTool)
		want  []string
		after []string // a restart
	}{
		"timer": {func(call callTool) {
			call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "later"})
		}, []string{"timer"}, []string{"timer"}},
		"question": {func(call callTool) {
			call("brain", "ask", map[string]any{"question": "Oat milk?"})
		}, []string{"answer"}, []string{"answer"}},
		"everything": {func(call callTool) {
			call("brain", "watch_state", map[string]any{"name": "home.away", "condition": "= true", "note": "gone"})
			call("brain", "subscribe", map[string]any{"subject": "evt.shop.open", "note": "open"})
			call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "later"})
			call("brain", "ask", map[string]any{"question": "Oat milk?"})
			call("brain", "start_worker", map[string]any{"goal": "Find a shop."})
		}, []string{"worker", "answer", "timer", "event"}, nil}, // the workers it lost wake it
	} {
		t.Run(name, func(t *testing.T) {
			st := &memStore{m: map[string]SessionView{}}
			r := newRig(t, Config{Store: st, Workers: newFakeWorkers()})
			r.on("buy milk", func(_ *testing.T, n int, _ string, call callTool) {
				if n == 1 {
					tc.calls(call)
				}
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "buy milk"})
			if got := waits(t, r, "brain.paused"); !slices.Equal(got, tc.want) {
				t.Fatalf("waits for %v, want %v", got, tc.want)
			}
			if err := r.sup.Close(); err != nil {
				t.Fatal(err)
			}
			if n := len(r.of("brain.paused")); n != 1 {
				t.Errorf("%d items after the stop, want 1", n)
			}
			if tc.after == nil {
				return
			}
			again := newRig(t, Config{Store: st})
			if got := waits(t, again, "brain.restored"); !slices.Equal(got, tc.after) {
				t.Errorf("restored, it waits for %v, want %v", got, tc.after)
			}
		})
	}
}

// TestPausedForARetry: a session whose start failed waits for its retry, after a
// restart too.
func TestPausedForARetry(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	r.on("buy milk", func(_ *testing.T, n int, _ string, call callTool) {
		if n == 1 {
			call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "the shop opens"})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "buy milk"})
	r.eng.mu.Lock()
	r.eng.startErrs = -1
	r.eng.mu.Unlock()
	r.advance(t, time.Hour)
	if got := waits(t, r, "brain.paused"); !slices.Equal(got, []string{"retry"}) {
		t.Fatalf("waits for %v", got)
	}
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	again := newRigAt(t, Config{Store: st}, &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}, r.clock.Now())
	if got := waits(t, again, "brain.restored"); !slices.Equal(got, []string{"retry"}) {
		t.Errorf("restored, it waits for %v", got)
	}
}
