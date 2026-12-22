package brain

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// slowClose makes closing thread's process hang until the test ends, and
// Close give up on it soon. It returns when the closing has begun.
func slowClose(t *testing.T, r *rig, thread string, during func()) <-chan struct{} {
	t.Helper()
	old := restartWait
	restartWait = 50 * time.Millisecond
	begun, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(release)
		// Not r.quiet: the test's context is done by now.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.sup.Quiet(ctx); err != nil {
			t.Error(err)
		}
		restartWait = old
	})
	var once sync.Once
	r.eng.onClose = func(th string) {
		if th != thread {
			return
		}
		once.Do(func() {
			if during != nil {
				during()
			}
			close(begun)
			<-release
		})
	}
	return begun
}

// TestRestoreSlowClose: a turn that ended well is over, however long its
// process takes to close: a restart gives its wakes to nobody, and what was
// said while it closed is given once.
func TestRestoreSlowClose(t *testing.T) {
	for _, c := range []struct {
		name, state string
		holds       bool
		late        bool
	}{
		{name: "done", state: StateDone},
		{name: "idle with a timer", state: StateIdle, holds: true},
		{name: "message while it closes", state: StateDone, late: true},
		{name: "message while a session with a timer closes", state: StateIdle, holds: true, late: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := &memStore{m: map[string]SessionView{}}
			r := newRig(t, Config{Store: st})
			r.on("pay the bill", func(_ *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
				if c.holds {
					call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "later"})
				}
				call("brain", "note", map[string]any{"kind": "tell", "text": "Paid."})
			})
			begun := slowClose(t, r, "th-1", func() {
				if !c.late {
					return
				}
				if err := r.sup.Task(front.Task{Thread: "th-1", Text: "and the other one"}); err != nil {
					t.Error(err)
				}
			})
			r.give(t, front.Task{New: true, Thread: "th-1", Text: "pay the bill"})
			<-begun
			// The Front hears the turn's note without waiting for the process.
			if n := r.Notes(); len(n) != 1 || n[0].Text != "Paid." {
				t.Errorf("notes while closing: %+v", n)
			}
			if err := r.sup.Close(); err != nil {
				t.Fatal(err)
			}
			v := st.get("th-1")
			var pending []string
			for _, w := range v.Pending {
				pending = append(pending, w.Text)
			}
			var want []string
			state := c.state
			if c.late {
				want = []string{"and the other one"}
				state = StateIdle // the message reopened it
			}
			if v.Interrupted || v.State != state || !slices.Equal(pending, want) {
				t.Fatalf("saved: state=%s interrupted=%v pending=%q, want %s, false, %q", v.State, v.Interrupted, pending, state, want)
			}
			// The turn's items are in its span; what came after it is not.
			turn := r.of("brain.turn")[0].Span
			for _, typ := range []string{"brain.note", "brain.turn_end", "brain.end"} {
				for _, it := range r.of(typ) {
					if it.Span != turn {
						t.Errorf("%s has span %q, want the turn's", typ, it.Span)
					}
				}
			}
			if wakes := r.of("brain.wake"); c.late && wakes[len(wakes)-1].Span != "" {
				t.Errorf("a message after the turn has its span")
			}

			r2 := newRig(t, Config{Store: st})
			r2.on("pay the bill", func(_ *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
				call("brain", "note", map[string]any{"kind": "tell", "text": "Done."}) // else the session is rescued
			})
			r2.quiet(t)
			turns := r2.envelopes("th-1")
			if !c.late {
				if len(turns) != 0 {
					t.Fatalf("run again after the restart: %q", turns)
				}
				return
			}
			if len(turns) != 1 || strings.Contains(turns[0], "cut short") {
				t.Fatalf("after the restart: %q", turns)
			}
			_, wakes, _ := strings.Cut(turns[0], "<wakes>")
			if strings.Contains(wakes, ">pay the bill") || strings.Count(wakes, ">and the other one") != 1 {
				t.Errorf("wakes: %s", wakes)
			}
		})
	}
}

// TestRestoreSlowCloseRescue: a turn that ended without telling the operator
// anything is still rescued when wisp stops while its process closes.
func TestRestoreSlowCloseRescue(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	begun := slowClose(t, r, "th-1", nil)
	r.give(t, front.Task{New: true, Thread: "th-1", Text: "pay the bill"})
	<-begun
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	v := st.get("th-1")
	if v.Interrupted || !v.Owed || len(v.Pending) != 1 || v.Pending[0].Origin != OriginRescue {
		t.Fatalf("saved: %+v", v)
	}
	r2 := newRig(t, Config{Store: st})
	r2.on("pay the bill", func(_ *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "I could not."})
	})
	r2.quiet(t)
	turns := r2.envelopes("th-1")
	if len(turns) != 1 || !strings.Contains(turns[0], "has heard nothing") || strings.Contains(turns[0], "cut short") {
		t.Fatalf("after the restart: %q", turns)
	}
}
