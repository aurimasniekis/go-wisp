package brain

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

func (r *rig) failStarts(n int) {
	r.eng.mu.Lock()
	r.eng.startErrs = n
	r.eng.mu.Unlock()
}

func (r *rig) envelopes(thread string) []string {
	r.eng.mu.Lock()
	defer r.eng.mu.Unlock()
	return append([]string(nil), r.eng.turns[thread]...)
}

// brainStarts counts the sessions' starts, leaving the advisor's out.
func (r *rig) brainStarts() int {
	r.eng.mu.Lock()
	defer r.eng.mu.Unlock()
	n := 0
	for _, s := range r.eng.starts {
		if _, ok := s.Servers["brain"]; ok {
			n++
		}
	}
	return n
}

func tellAndFinish(t *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
	call("brain", "note", map[string]any{"kind": "tell", "text": "Done."})
	call("brain", "finish", map[string]any{"summary": "done"})
}

// TestStartFailsOnce: the rescue turn starts, and gets the task the failed
// start never delivered.
func TestStartFailsOnce(t *testing.T) {
	r := newRig(t, Config{})
	r.on("water the plants", tellAndFinish)
	r.failStarts(1)
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	env := r.envelopes("J1")
	if len(env) != 1 || !strings.Contains(env[0], `origin="front"`) || !strings.Contains(env[0], `origin="rescue"`) {
		t.Fatalf("envelopes = %q", env)
	}
	if n := r.Notes(); len(n) != 1 || n[0].Text != "Done." {
		t.Fatalf("notes = %+v", n)
	}
	if s := r.session(t, "J1"); s.State != StateDone || len(s.Pending) != 0 {
		t.Fatalf("session = %+v", s)
	}
}

// TestStartKeepsFailing: one rescue, one note, and no more starts until a
// later message, which runs once the engine works again.
func TestStartKeepsFailing(t *testing.T) {
	r := newRig(t, Config{})
	r.on("water the plants", tellAndFinish)
	r.failStarts(-1)
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	if n := r.brainStarts(); n != 2 {
		t.Fatalf("%d starts, want 2 (the task, its rescue)", n)
	}
	notes := r.Notes()
	if len(notes) != 1 || !strings.Contains(notes[0].Text, "stopped without a result") || !strings.Contains(notes[0].Text, "no such container") {
		t.Fatalf("notes = %+v", notes)
	}
	if s := r.session(t, "J1"); s.State != StateIdle || s.Error == "" || len(s.Pending) != 0 {
		t.Fatalf("session = %+v", s)
	}

	// Asked again while it still fails: one start, one note, no rescue.
	r.task(t, front.Task{Thread: "J1", Text: "try again"})
	if n := r.brainStarts(); n != 3 {
		t.Fatalf("%d starts, want 3", n)
	}
	if n := r.Notes(); len(n) != 2 {
		t.Fatalf("notes = %+v", n)
	}

	r.failStarts(0)
	r.task(t, front.Task{Thread: "J1", Text: "now try"})
	if env := r.envelopes("J1"); len(env) != 1 || !strings.Contains(env[0], "now try") || !strings.Contains(env[0], "water the plants") {
		t.Fatalf("envelopes = %q", env)
	}
	if n := r.Notes(); len(n) != 3 || n[2].Text != "Done." {
		t.Fatalf("notes = %+v", n)
	}
}

// TestStartFailsWithAMessageWaiting: a message that arrives while the last
// attempt fails is still owed its own answer.
func TestStartFailsWithAMessageWaiting(t *testing.T) {
	r := newRig(t, Config{})
	r.failStarts(-1)
	// The starts are the task's, the advisor's, then the rescue's.
	r.eng.onStart = func(n int) {
		if n == 3 {
			if err := r.sup.Task(front.Task{Thread: "J1", Text: "and the lawn"}); err != nil {
				t.Error(err)
			}
		}
	}
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	if n := r.Notes(); len(n) != 2 {
		t.Fatalf("notes = %+v", n)
	}
	if n := r.brainStarts(); n != 3 {
		t.Fatalf("%d starts, want 3", n)
	}
}

// TestStartFailureKeepsHolds: a session nobody is waiting on stays silent,
// keeps what it holds, and its next turn gets the wake it missed.
func TestStartFailureKeepsHolds(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	r.on("watch the backups", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "subscribe", map[string]any{"subject": "evt.backup.*", "repeat": true, "note": "tell if one fails"})
			call("brain", "note", map[string]any{"kind": "tell", "text": "Watching."})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "watch the backups"})
	r.failStarts(1)
	r.sup.OnEvent(Event{Subject: "evt.backup.first", At: r.clock.Now()})
	r.quiet(t)
	s := r.session(t, "J1")
	if s.State != StateIdle || len(s.Subs) != 1 || len(s.Pending) != 1 || len(r.Notes()) != 1 {
		t.Fatalf("session = %+v, notes = %+v", s, r.Notes())
	}
	r.sup.OnEvent(Event{Subject: "evt.backup.second", At: r.clock.Now()})
	r.quiet(t)
	env := r.envelopes("J1")
	if last := env[len(env)-1]; !strings.Contains(last, "evt.backup.first") || !strings.Contains(last, "evt.backup.second") {
		t.Fatalf("envelope = %q", last)
	}
}

// TestStoredFailedSessionReopens: a session an earlier version left failed
// takes a message again.
func TestStoredFailedSessionReopens(t *testing.T) {
	st := &memStore{m: map[string]SessionView{"J1": {Thread: "J1", Purpose: "water the plants", Origin: OriginFront, State: StateFailed}}}
	r := newRig(t, Config{Store: st})
	r.on("water the plants", tellAndFinish)
	r.task(t, front.Task{Thread: "J1", Text: "try again"})
	if s := r.session(t, "J1"); s.State != StateDone || s.Turns != 1 {
		t.Fatalf("session = %+v", s)
	}
}
