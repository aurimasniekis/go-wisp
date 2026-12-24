package brain

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// lineRoutine is a job nobody waits for.
var lineRoutine = Routine{ID: "r", Subject: "evt.x", Description: "routine job"}

// routineRun starts a run of lineRoutine and returns its thread.
func (r *rig) routineRun(t *testing.T) string {
	t.Helper()
	before := len(r.sup.Sessions())
	r.sup.OnEvent(Event{Subject: "evt.x", At: r.clock.Now()})
	all := r.sup.Sessions()
	if len(all) != before+1 {
		t.Fatal("no run of the routine")
	}
	return all[before].Thread
}

func (r *rig) newJob(t *testing.T, thread string) {
	t.Helper()
	r.give(t, front.Task{Thread: thread, New: true, Text: "job " + thread})
}

// run lets the running turn end, once for each of want, and checks who is next.
func (g *gate) run(t *testing.T, want ...string) {
	t.Helper()
	for _, w := range want {
		g.free <- struct{}{}
		if th := g.next(t); th != w {
			t.Fatalf("%s runs, want %s", th, w)
		}
	}
}

// later moves the clock and fires what is due, without waiting for the turns to
// end, as rig.advance does.
func (r *rig) later(d time.Duration) {
	r.clock.Advance(d)
	r.sup.Tick()
}

// waitingNotes are the notes so far that say a job waits.
func (r *rig) waitingNotes() []front.Note {
	return slices.DeleteFunc(r.Notes(), func(n front.Note) bool { return !n.Waiting })
}

// The operator's jobs go before the others, each group in its order, and a
// waiting job moves up when a message of theirs joins it.
func TestLineOrder(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1, Routines: []Routine{lineRoutine}})
	g := newGate(r)
	r.newJob(t, "J0")
	g.next(t)
	a, b, c := r.routineRun(t), r.routineRun(t), r.routineRun(t)
	r.newJob(t, "J1")
	r.newJob(t, "J2")
	r.give(t, front.Task{Thread: c, Text: "and tell me"})
	g.run(t, c, "J1", "J2", a, b)
	g.free <- struct{}{}
	r.quiet(t)
}

// The others are passed at most maxPassed times.
func TestLineNoStarving(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1, Routines: []Routine{lineRoutine}})
	g := newGate(r)
	r.newJob(t, "J0")
	g.next(t)
	a, b := r.routineRun(t), r.routineRun(t)
	for i := range 2*maxPassed + 1 {
		r.newJob(t, fmt.Sprint("J", i+1))
	}
	g.run(t, "J1", "J2", "J3", a, "J4", "J5", "J6", b, "J7")
	g.free <- struct{}{}
	r.quiet(t)
}

// The line made anew after a restart has the same order.
func TestLineRestart(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	cfg := Config{Store: st, ParallelTurns: 1, Routines: []Routine{lineRoutine}}
	r := newRig(t, cfg)
	g := newGate(r)
	r.newJob(t, "J0")
	g.next(t)
	a := r.routineRun(t)
	r.newJob(t, "J1")
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}

	eng := &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}
	again := newGate(&rig{eng: eng})
	r = newRigWith(t, cfg, eng)
	first := again.next(t)
	if first != "J0" {
		t.Fatalf("%s runs first", first)
	}
	again.run(t, "J1", a)
	again.free <- struct{}{}
	r.quiet(t)
}

// A job that only still owes the operator its answer is theirs after a restart
// too: it goes before an older routine, whose turn takes the one place for the
// others.
func TestLineRestartOwed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		wakes []Wake
	}{
		{"its rescue waited", StateQueued, []Wake{{ID: "w2", Origin: OriginRescue, Thread: "J1", Text: "say something"}}},
		{"killed in its turn", StateActive, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &memStore{m: map[string]SessionView{
				"A": {Thread: "A", Purpose: "routine job", Origin: OriginRoutine, Routine: "r", Started: t0.Add(-time.Hour), State: StateQueued,
					Pending: []Wake{{ID: "w1", Origin: OriginRoutine, Thread: "A", Text: "run"}}},
				"J1": {Thread: "J1", Purpose: "job J1", Origin: OriginFront, Started: t0.Add(-time.Minute), State: tc.state,
					Turns: 1, Owed: true, Pending: tc.wakes},
			}}
			eng := &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}
			g := newGate(&rig{eng: eng})
			r := newRigWith(t, Config{Store: st, ParallelTurns: 1, Routines: []Routine{lineRoutine}}, eng)
			if th := g.next(t); th != "J1" {
				t.Fatalf("%s runs first", th)
			}
			g.run(t, "A")
			g.free <- struct{}{}
			r.quiet(t)
		})
	}
}

// A job the operator waits for that is in line for waitNotice is said to wait,
// once; the word is withdrawn when it starts, and its answer still comes.
func TestWaitNotice(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1})
	g := newGate(r)
	r.newJob(t, "J0")
	g.next(t)
	r.newJob(t, "J1")
	if next, ok := r.sup.NextDue(); !ok || !next.Equal(r.clock.Now().Add(waitNotice)) {
		t.Fatalf("next due %s, %v", next, ok)
	}
	r.later(waitNotice - time.Second)
	if n := r.waitingNotes(); len(n) != 0 {
		t.Fatalf("too soon: %+v", n)
	}
	r.later(time.Second)
	r.later(time.Hour)
	got := r.waitingNotes()
	if len(got) != 1 || got[0].Thread != "J1" || got[0].Kind != front.NoteTell || !strings.Contains(got[0].Text, "has not started yet") ||
		!strings.Contains(got[0].Text, "The job: job J1.") ||
		strings.Contains(got[0].Text, "added") || got[0].Withdrawn() {
		t.Fatalf("notices %+v", got)
	}
	if s := r.session(t, "J1"); s.State != StateQueued || !s.Owed || s.Notes != 0 {
		t.Errorf("J1 = %+v", s)
	}
	if _, ok := r.sup.NextDue(); ok {
		t.Error("still due: Run would spin")
	}
	g.run(t, "J1")
	if !got[0].Withdrawn() {
		t.Error("not withdrawn by the start")
	}
	g.free <- struct{}{}
	r.quiet(t)
	if !slices.ContainsFunc(r.Notes(), func(n front.Note) bool { return n.Thread == "J1" && !n.Waiting && n.Text == "Done." }) {
		t.Errorf("no answer of J1: %+v", r.Notes())
	}
	if s := r.session(t, "J1"); s.Owed || s.Notes != 1 {
		t.Errorf("J1 = %+v", s)
	}
}

// No word of a short wait, or of a job nobody waits for.
func TestNoWaitNotice(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1, Routines: []Routine{lineRoutine}})
	g := newGate(r)
	r.newJob(t, "J0")
	g.next(t)
	r.newJob(t, "J1")
	a := r.routineRun(t)
	r.later(waitNotice - time.Second)
	g.run(t, "J1")
	r.later(time.Hour)
	if n := r.waitingNotes(); len(n) != 0 {
		t.Fatalf("notices %+v", n)
	}
	g.run(t, a)
	g.free <- struct{}{}
	r.quiet(t)
}

// A message that joins a waiting job starts the time when nobody waited for it
// before, and the word says that it is read later.
func TestWaitNoticeJoined(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1, Routines: []Routine{lineRoutine}})
	g := newGate(r)
	r.newJob(t, "J0")
	g.next(t)
	a := r.routineRun(t)
	r.later(time.Hour)
	r.give(t, front.Task{Thread: a, Text: "tell me how it goes"})
	r.later(waitNotice - time.Second)
	if n := r.waitingNotes(); len(n) != 0 {
		t.Fatalf("too soon: %+v", n)
	}
	r.later(time.Second)
	if n := r.waitingNotes(); len(n) != 1 || n[0].Thread != a || !strings.HasSuffix(n[0].Text, "What you added is read then.") {
		t.Fatalf("notices %+v", n)
	}
	g.run(t, a)
	g.free <- struct{}{}
	r.quiet(t)
}

// A closed supervisor says nothing of the jobs left in its line.
func TestNoWaitNoticeOnceClosed(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1})
	g := newGate(r)
	r.newJob(t, "J0")
	g.next(t)
	r.newJob(t, "J1")
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	r.later(time.Hour)
	if n := r.waitingNotes(); len(n) != 0 {
		t.Fatalf("notices %+v", n)
	}
	if next, ok := r.sup.NextDue(); ok {
		t.Errorf("due %s", next)
	}
}

// That a job waited is no line of its record for the advisor.
func TestWaitNoticeNotInHistory(t *testing.T) {
	ss := &session{}
	ss.remember("brain.note", front.Note{Kind: front.NoteTell, Waiting: true, Text: "It waits."})
	ss.remember("brain.note", front.Note{Kind: front.NoteTell, Text: "Done."})
	if want := []string{"note tell: Done."}; !slices.Equal(ss.history, want) {
		t.Errorf("history %q, want %q", ss.history, want)
	}
}

// Run wakes for it on its own.
func TestWaitNoticeOnTheClock(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1})
	g := newGate(r)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go r.sup.Run(ctx)
	r.newJob(t, "J0")
	g.next(t)
	r.newJob(t, "J1")
	if err := r.clock.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(waitNotice)
	for len(r.waitingNotes()) == 0 {
		if ctx.Err() != nil {
			t.Fatal("no notice")
		}
		time.Sleep(time.Millisecond)
	}
	g.run(t, "J1")
	g.free <- struct{}{}
	r.quiet(t)
}
