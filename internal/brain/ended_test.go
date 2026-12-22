package brain

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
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
				// Saved before the close: a killed wisp finds the turn over.
				waitSaved(t, st, "th-1", func(v SessionView) bool { return v.State == c.state && !v.Interrupted })
				if !c.late {
					return
				}
				if err := r.sup.Task(front.Task{Thread: "th-1", Text: "and the other one"}); err != nil {
					t.Error(err)
				}
			})
			// What the turn had to save is written before it ends, so only the
			// end itself can bring the save that the close waits for.
			r.sup.cfg.Sink = sinkFunc(func(it trace.Item) {
				r.items.Emit(it)
				if it.Type != "brain.turn_end" {
					return
				}
				waitSaved(t, st, "th-1", func(v SessionView) bool {
					r.sup.dmu.Lock()
					defer r.sup.dmu.Unlock()
					return v.Turns == 1 && len(r.sup.dirty) == 0
				})
				time.Sleep(20 * time.Millisecond)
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

// TestRestoreFailedSlowClose: a turn that failed by itself has its rescue saved
// before its process closes, so a wisp that stops meanwhile neither loses the
// job nor takes the turn for a cut one. The rescue is the only one: when it
// fails too, the operator is told once, after a restart as well.
func TestRestoreFailedSlowClose(t *testing.T) {
	for _, c := range []struct {
		name    string
		outlive bool // the close takes longer than Close waits
	}{
		{name: "closes within the wait"},
		{name: "closes after the wait", outlive: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := &memStore{m: map[string]SessionView{}}
			r := newRig(t, Config{Store: st})
			r.eng.errs = 1
			begun, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			r.eng.onClose = func(string) {
				once.Do(func() {
					close(begun)
					<-release
				})
			}
			if c.outlive {
				old := restartWait
				restartWait = 50 * time.Millisecond
				t.Cleanup(func() { restartWait = old })
			}
			r.give(t, front.Task{New: true, Thread: "th-1", Text: "pay the bill"})
			<-begun
			// A killed wisp finds the rescue too.
			waitSaved(t, st, "th-1", func(v SessionView) bool {
				return v.State == StateIdle && len(v.Pending) == 1 && v.Pending[0].Origin == OriginRescue
			})
			closed := make(chan error)
			go func() { closed <- r.sup.Close() }()
			<-r.sup.ctx.Done()
			if !c.outlive {
				close(release)
			}
			if err := <-closed; err != nil {
				t.Fatal(err)
			}
			v := st.get("th-1")
			if c.outlive {
				close(release)
				r.quiet(t)
			}
			if v.Interrupted || !v.Owed || len(v.Pending) != 1 || v.Pending[0].Origin != OriginRescue || v.Pending[0].ID == "" {
				t.Fatalf("saved: %+v", v)
			}

			r2 := newRig(t, Config{Store: st})
			r2.eng.errs = 1 // it fails again
			r2.eng.onClose = func(string) {
				// The Front hears it stopped without waiting for the process.
				if n := r2.Notes(); len(n) != 1 {
					t.Errorf("notes while closing: %+v", n)
				}
			}
			r2.quiet(t)
			turns := r2.envelopes("th-1")
			if len(turns) != 1 || !strings.Contains(turns[0], "has heard nothing") || strings.Contains(turns[0], "cut short") ||
				!strings.Contains(turns[0], v.Pending[0].ID) {
				t.Fatalf("after the restart: %q", turns)
			}
			if n := r2.Notes(); len(n) != 1 || !strings.Contains(n[0].Text, "stopped without a result") {
				t.Fatalf("notes: %+v", n)
			}
			if err := r2.sup.Close(); err != nil {
				t.Fatal(err)
			}
			if n := r2.Notes(); len(n) != 1 {
				t.Errorf("notes after closing: %+v", n)
			}
			if v := st.get("th-1"); v.Owed || v.Interrupted || len(v.Pending) != 0 {
				t.Fatalf("saved after the second failure: %+v", v)
			}
		})
	}
}

// TestWakesAfterFinish: what waits for a session that finished in the same
// turn is dropped when it asked for it itself; a message is kept and reopens
// it, with and without a restart.
func TestWakesAfterFinish(t *testing.T) {
	for _, c := range []struct {
		name    string
		arrive  func(r *rig) error
		message string
	}{
		{name: "event", arrive: func(r *rig) error {
			r.sup.OnEvent(Event{Subject: "evt.x", At: r.clock.Now()})
			return nil
		}},
		{name: "timer", arrive: func(r *rig) error {
			r.clock.Advance(time.Hour)
			r.sup.Tick()
			return nil
		}},
		{name: "message", message: "and the other one", arrive: func(r *rig) error {
			r.sup.OnEvent(Event{Subject: "evt.x", At: r.clock.Now()})
			return r.sup.Task(front.Task{Thread: "th-1", Text: "and the other one"})
		}},
		{name: "API wake", message: "delivered by the API", arrive: func(r *rig) error {
			return r.sup.Wake(Wake{Thread: "th-1", Text: "delivered by the API"})
		}},
	} {
		for _, restart := range []bool{false, true} {
			for _, fails := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s restart %v fails %v", c.name, restart, fails), func(t *testing.T) {
					st := &memStore{m: map[string]SessionView{}}
					r := newRig(t, Config{Store: st})
					script := func(_ *testing.T, _ int, text string, call func(string, string, map[string]any) string) {
						call("brain", "note", map[string]any{"kind": "tell", "text": "Paid."})
						if strings.Contains(text, ">pay the bill</wake>") {
							call("brain", "subscribe", map[string]any{"subject": "evt.x", "note": "x"})
							call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "later"})
							call("brain", "finish", map[string]any{"summary": "paid"})
							if err := c.arrive(r); err != nil {
								t.Error(err)
							}
							if fails {
								r.eng.mu.Lock()
								r.eng.failAfter = true
								r.eng.mu.Unlock()
							}
							return
						}
						// The message's turn: what it holds now is kept.
						call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "new"})
					}
					r.on("pay the bill", script)
					var begun <-chan struct{}
					if restart {
						begun = slowClose(t, r, "th-1", nil)
					}
					r.give(t, front.Task{New: true, Thread: "th-1", Text: "pay the bill"})
					last := r
					if restart {
						<-begun
						if err := r.sup.Close(); err != nil {
							t.Fatal(err)
						}
						last = newRig(t, Config{Store: st})
						last.on("pay the bill", script)
					}
					last.quiet(t)
					turns := last.envelopes("th-1")
					if !restart {
						turns = turns[1:]
					}
					s := last.session(t, "th-1")
					if c.message == "" {
						if len(turns) != 0 || s.State != StateDone || len(s.Pending) != 0 {
							t.Fatalf("turns %q, session %+v", turns, s)
						}
						return
					}
					if len(turns) != 1 {
						t.Fatalf("turns: %q", turns)
					}
					_, wakes, _ := strings.Cut(turns[0], "<wakes>")
					wakes, mine, _ := strings.Cut(wakes, "</wakes>")
					if strings.Contains(mine, "evt.x") || strings.Count(wakes, ">"+c.message) != 1 || strings.Contains(wakes, "evt.x") {
						t.Errorf("wakes: %s", wakes)
					}
					if s.State != StateIdle || len(s.Timers) == 0 || !slices.ContainsFunc(s.Timers, func(x Timer) bool { return x.Note == "new" }) {
						t.Errorf("after the message's turn: %+v", s)
					}
				})
			}
		}
	}
}

type sinkFunc func(trace.Item)

func (f sinkFunc) Emit(it trace.Item) { f(it) }

func waitSaved(t *testing.T, st *memStore, thread string, ok func(SessionView) bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(st.get(thread)); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("saved: %+v", st.get(thread))
			return
		}
	}
}
