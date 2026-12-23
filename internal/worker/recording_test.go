package worker

import (
	"os"
	"testing"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/term/recording"
)

// count is how many events of this kind were reported.
func (r *rig) count(kind string) (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range r.evs {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

// TestWorking: a worker that works again after anything else says so, once.
func TestWorking(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	r.waitEvent(EventStarted)
	r.m.state(in.ID, interactive.State{Phase: interactive.PhaseIdle, Turn: 1})
	before := r.count(EventWorking)
	r.m.state(in.ID, interactive.State{Phase: interactive.PhaseWorking, Turn: 1})
	r.m.state(in.ID, interactive.State{Phase: interactive.PhaseWorking, Turn: 1})
	eventually(t, "the working event", func() bool { return r.count(EventWorking) == before+1 })
}

// TestWorkingAsATurnEnds: a next turn that has begun when a turn is told to
// have ended is told after it, so the worker doesn't count as waiting.
func TestWorkingAsATurnEnds(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	r.waitEvent(EventStarted)
	eventually(t, "the recorder to open", func() bool {
		res, err := recording.Read(os.DirFS(r.m.RecordingDir(in.ID)), 0)
		return err == nil && len(res.Records) > 0
	})
	r.fake.SetStatus(in.ID, core.Status{State: core.StatusWorking})
	r.waitEvent(EventWorking)
	// The next turn begins as this one ends.
	r.fake.SetStatus(in.ID, core.Status{State: core.StatusIdle})
	r.fake.SetStatus(in.ID, core.Status{State: core.StatusWorking})
	r.waitEvent(EventTurn)
	eventually(t, "working after the turn", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		var last string
		for _, ev := range r.evs {
			if ev.Kind == EventTurn || ev.Kind == EventWorking {
				last = ev.Kind
			}
		}
		return last == EventWorking
	})
}

// TestRecordingState: a recording is written while its worker runs, and is full
// once it reached its limit.
func TestRecordingState(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.m.Recording(in.ID) || r.m.Full(in.ID) || r.m.Recording("w-nope") || r.m.Full("w-nope") {
		t.Fatal("a worker that runs is recorded, and not full")
	}
	if _, err := r.m.Stop(t.Context(), in.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the recording's end", func() bool { return !r.m.Recording(in.ID) })
}
