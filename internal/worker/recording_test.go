package worker

import (
	"testing"

	"github.com/aurimasniekis/go-x/claude/interactive"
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
