package brain

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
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
	if len(notes) != 1 || !strings.Contains(notes[0].Text, "stopped without a result") || !strings.Contains(notes[0].Text, "because something went wrong") {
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

// TestStartFailsForAQueuedMessage: a note of the turn that ran while a
// message waited doesn't answer it: when its start fails, it is rescued.
func TestStartFailsForAQueuedMessage(t *testing.T) {
	r := newRig(t, Config{})
	r.on("water the plants", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n != 1 {
			return
		}
		if err := r.sup.Task(front.Task{Thread: "J1", Text: "and the lawn"}); err != nil {
			t.Error(err)
		}
		r.failStarts(1)
		call("brain", "note", map[string]any{"kind": "tell", "text": "Watered."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	env := r.envelopes("J1")
	if len(env) != 2 || !strings.Contains(env[1], "and the lawn") || !strings.Contains(env[1], `origin="rescue"`) {
		t.Fatalf("envelopes = %q", env)
	}
}

// TestStartFailsAtRandom: over several threads and messages, with starts
// failing at random, every message of the operator runs or is answered with a
// note that its job stopped.
func TestStartFailsAtRandom(t *testing.T) {
	for seed := range uint64(30) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := newRig(t, Config{})
			var mu sync.Mutex
			rnd := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a test's dice
			roll := func(n int) int {
				mu.Lock()
				defer mu.Unlock()
				return rnd.IntN(n)
			}
			var sent []string // "thread message"
			send := func(thread string, fresh bool) {
				mu.Lock()
				msg := fmt.Sprintf("message-%d.", len(sent))
				sent = append(sent, thread+" "+msg)
				mu.Unlock()
				if err := r.sup.Task(front.Task{Thread: thread, New: fresh, Text: msg}); err != nil {
					t.Error(err)
				}
			}
			more := func(thread string) {
				mu.Lock()
				n := len(sent)
				mu.Unlock()
				if n < 20 && roll(3) == 0 {
					send(thread, false)
				}
			}
			r.eng.failStart = func() bool { return roll(3) == 0 }
			r.on("<turn", func(t *testing.T, _ int, text string, call func(string, string, map[string]any) string) {
				thread := "J1"
				for _, th := range []string{"J2", "J3"} {
					if strings.Contains(text, ">"+th+" job<") {
						thread = th
					}
				}
				more(thread)
				if roll(2) == 0 {
					call("brain", "note", map[string]any{"kind": "tell", "text": "Noted."})
				}
				more(thread)
			})
			for _, th := range []string{"J1", "J2", "J3"} {
				mu.Lock()
				msg := th + " job"
				mu.Unlock()
				if err := r.sup.Task(front.Task{Thread: th, New: true, Text: msg}); err != nil {
					t.Fatal(err)
				}
				send(th, false)
			}
			r.quiet(t)

			for _, s := range r.sup.Sessions() {
				for _, w := range s.Pending {
					if w.Origin == OriginFront {
						t.Errorf("%s: %q is stranded", s.Thread, w.Text)
					}
				}
			}
			for _, m := range sent {
				thread, msg, _ := strings.Cut(m, " ")
				if slices.ContainsFunc(r.envelopes(thread), func(e string) bool { return strings.HasPrefix(e, "<turn") && strings.Contains(e, msg) }) {
					continue
				}
				if !slices.ContainsFunc(r.Notes(), func(n front.Note) bool {
					return n.Thread == thread && strings.Contains(n.Text, "stopped without a result")
				}) {
					t.Errorf("%s: %q was neither run nor answered", thread, msg)
				}
			}
		})
	}
}

// TestFailedRoutineRunEnds: a routine run that can't start ends, and a
// restart doesn't run it.
func TestFailedRoutineRunEnds(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	cfg := Config{Store: st, Routines: []Routine{{ID: "morning", Subject: "evt.morning", Description: "say the weather"}}}
	r := newRig(t, cfg)
	r.failStarts(-1)
	for range 3 {
		r.sup.OnEvent(Event{Subject: "evt.morning", At: r.clock.Now()})
		r.quiet(t)
		giveUp(t, r)
	}
	sessions := r.sup.Sessions()
	if len(sessions) != 3 || r.brainStarts() != 12 || len(r.Notes()) != 3 {
		t.Fatalf("sessions = %+v, starts = %d, notes = %+v", sessions, r.brainStarts(), r.Notes())
	}
	for _, s := range sessions {
		if s.State != StateDone || len(s.Pending) != 0 || s.Error == "" {
			t.Fatalf("session = %+v", s)
		}
	}
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	again := newRig(t, cfg)
	again.quiet(t)
	if n := again.brainStarts(); n != 0 {
		t.Fatalf("%d starts after the restart", n)
	}
}

// TestStoppedNoteKeepsReminders: the note that a job stopped drops the
// operator's words, not the wakes they were never told about.
func TestStoppedNoteKeepsReminders(t *testing.T) {
	r := newRig(t, Config{})
	r.on("remind me", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "wake_at", map[string]any{"in_minutes": 5, "note": "call the dentist"})
			call("brain", "note", map[string]any{"kind": "tell", "text": "I will."})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
	r.failStarts(-1)
	r.clock.Advance(5 * time.Minute)
	r.sup.Tick()
	r.quiet(t)
	r.task(t, front.Task{Thread: "J1", Text: "did you?"})
	p := r.session(t, "J1").Pending
	if len(p) != 1 || p[0].Origin != OriginSchedule || len(r.Notes()) != 2 {
		t.Fatalf("pending = %+v, notes = %+v", p, r.Notes())
	}
}

// afreshEngine begins every resumed conversation afresh.
type afreshEngine struct{ Engine }

type afreshConv struct{ Conversation }

func (afreshConv) Afresh() bool { return true }

func (e afreshEngine) Start(ctx context.Context, spec StartSpec) (Conversation, error) {
	c, err := e.Engine.Start(ctx, spec)
	if err != nil || spec.Resume == "" {
		return c, err
	}
	return afreshConv{c}, nil
}

// TestBegunAfreshIsSaid: the turn of a conversation begun afresh says so,
// gets the memory block again, and the problem is recorded.
func TestBegunAfreshIsSaid(t *testing.T) {
	r := newRig(t, Config{Memory: &fakeMemory{text: "Likes tea.", rev: "1"}})
	r.sup.cfg.Engine = afreshEngine{r.eng}
	r.on("water the plants", func(t *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Done."})
	})
	r.on("and the lawn", tellAndFinish)
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	if err := r.sup.Task(front.Task{Thread: "J1", Text: "and the lawn"}); err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
	env := r.envelopes("J1")
	if len(env) != 2 || strings.Contains(env[0], "is gone") || !strings.Contains(env[1], "conversation of this session is gone") || !strings.Contains(env[1], "Likes tea.") {
		t.Fatalf("envelopes = %q", env)
	}
	if !slices.ContainsFunc(r.items.Items(), func(it trace.Item) bool {
		d, ok := it.Data.(map[string]any)
		return it.Type == "brain.problem" && ok && d["lost"] == "claude-J1"
	}) {
		t.Fatal("no brain.problem")
	}
}
