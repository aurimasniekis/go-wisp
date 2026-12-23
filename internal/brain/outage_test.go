package brain

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

type callTool = func(server, tool string, args map[string]any) string

func say(call callTool, text string) {
	call("brain", "note", map[string]any{"kind": "tell", "text": text})
}

// minutes lets n minutes pass, one at a time.
func (r *rig) minutes(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.advance(t, time.Minute)
	}
}

func (r *rig) open() int {
	n := 0
	for _, s := range r.sup.Sessions() {
		if s.State != StateDone {
			n++
		}
	}
	return n
}

// TestRoutineOutage: while a routine's runs can't start, or fail, a new run
// takes the place of the one that waits, and the operator hears of it once
// until one works, also over a restart.
func TestRoutineOutage(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(r *rig, on bool)
	}{
		{"starts", func(r *rig, on bool) {
			if on {
				r.failStarts(-1)
			} else {
				r.failStarts(0)
			}
		}},
		{"turns", func(r *rig, on bool) {
			if on {
				r.failTurns(1 << 30)
			} else {
				r.failTurns(0)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Store: &memStore{m: map[string]SessionView{}},
				Routines: []Routine{{ID: "look", Cron: "* * * * *", Description: "look at the door"}}}
			r := newRig(t, cfg)
			tc.fail(r, true)
			for range 90 {
				r.minutes(t, 1)
				if n := r.open(); n > 1 {
					t.Fatalf("%d open runs", n)
				}
			}
			if n := r.Notes(); len(n) != 1 || !strings.Contains(n[0].Text, "look at the door") || !strings.Contains(n[0].Text, "not told again") {
				t.Fatalf("notes = %+v", n)
			}
			if err := r.sup.Close(); err != nil {
				t.Fatal(err)
			}

			eng := &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}
			again := newRigAt(t, cfg, eng, r.clock.Now())
			tc.fail(again, true)
			again.minutes(t, 60)
			if n := again.Notes(); len(n) != 0 {
				t.Fatalf("notes after the restart = %+v", n)
			}
			tc.fail(again, false)
			again.minutes(t, 3)
			if n := again.open(); n != 0 {
				t.Fatalf("%d open runs once it works", n)
			}
			tc.fail(again, true)
			again.minutes(t, 60)
			if n := again.Notes(); len(n) != 1 {
				t.Fatalf("notes of the next outage = %+v", n)
			}
		})
	}
}

// TestRoutineEventsJoin: events are not alike, so the ones that come during an
// outage are kept, in one run.
func TestRoutineEventsJoin(t *testing.T) {
	r := newRig(t, Config{Routines: []Routine{{ID: "parcel", Subject: "evt.parcel.*.delivered", Description: "tell what came"}}})
	r.failStarts(-1)
	for _, what := range []string{"book", "lamp"} {
		r.sup.OnEvent(Event{Subject: "evt.parcel." + what + ".delivered", Data: map[string]any{"what": what}, At: r.clock.Now()})
		r.quiet(t)
	}
	r.failStarts(0)
	r.minutes(t, 1)
	s := r.sup.Sessions()
	if len(s) != 1 || len(r.envelopes(s[0].Thread)) != 1 {
		t.Fatalf("sessions = %+v", s)
	}
	if env := r.envelopes(s[0].Thread)[0]; !strings.Contains(env, "book") || !strings.Contains(env, "lamp") {
		t.Fatalf("envelope = %q", env)
	}
}

// TestLeftOutIsNamed: of more wakes than are kept, the repeated ones go first,
// and the others are named to the session, or to the operator.
func TestLeftOutIsNamed(t *testing.T) {
	wake := func(t *testing.T, r *rig, texts ...string) {
		t.Helper()
		r.sup.Batch(func() {
			for _, text := range texts {
				if err := r.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: text}); err != nil {
					t.Fatal(err)
				}
			}
		})
		r.quiet(t)
	}
	var reports []string
	for i := range maxUnseen + 2 {
		reports = append(reports, fmt.Sprintf("report %02d.", i))
	}
	t.Run("repeated", func(t *testing.T) {
		r := reminder(t, Config{})
		wake(t, r, append([]string{"once"}, slices.Repeat([]string{"same"}, maxUnseen+5)...)...)
		r.failStarts(0)
		r.minutes(t, 1)
		env := r.envelopes("J1")
		if last := env[len(env)-1]; !strings.Contains(last, ">once<") || !strings.Contains(last, "call the dentist") || strings.Contains(last, "Left out") {
			t.Fatalf("envelope = %q", last)
		}
	})
	t.Run("the session", func(t *testing.T) {
		r := reminder(t, Config{})
		wake(t, r, reports...)
		wake(t, r, "one more")
		r.failStarts(0)
		r.minutes(t, 1)
		env := r.envelopes("J1")
		last := env[len(env)-1]
		if strings.Count(last, "Left out: ") != 1 || !strings.Contains(last, "Left out: call the dentist; handling a worker's report: report 00.") || !strings.Contains(last, "one more") {
			t.Fatalf("envelope = %q", last)
		}
	})
	t.Run("the operator", func(t *testing.T) {
		r := reminder(t, Config{})
		wake(t, r, reports...)
		giveUp(t, r)
		n := r.Notes()
		if last := n[len(n)-1].Text; len(n) != 2 || !strings.Contains(last, fmt.Sprintf("%d more", maxUnseen+3-maxLost)) {
			t.Fatalf("notes = %+v", n)
		}
	})
	t.Run("the operator, after a restart", func(t *testing.T) {
		st := &memStore{m: map[string]SessionView{}}
		r := reminder(t, Config{Store: st})
		wake(t, r, append(reports, slices.Repeat([]string{"same"}, 3)...)...)
		if err := r.sup.Close(); err != nil {
			t.Fatal(err)
		}
		v := st.get("J1")
		i := slices.IndexFunc(v.Pending, func(w Wake) bool { return w.Data[leftOut] != nil })
		if i < 0 {
			t.Fatalf("pending = %+v", v.Pending)
		}
		if names, _ := v.Pending[i].leftOut(); !slices.Contains(names, "call the dentist") {
			t.Fatalf("names = %q", names)
		}
	})
}

// TestMessageAsTheSessionGivesUp: a message that comes right as a session ends
// reopens it: its turn can ask and hold things.
func TestMessageAsTheSessionGivesUp(t *testing.T) {
	r := reminder(t, Config{})
	var asked string
	// In place of reminder's own script: the message's envelope has the job too.
	r.on("remind me", func(_ *testing.T, _ int, _ string, call callTool) {
		asked = call("brain", "ask", map[string]any{"question": "Shall I try again?"})
	})
	onNote, sent := r.sup.cfg.OnNote, false
	r.sup.cfg.OnNote = func(ns ...front.Note) {
		onNote(ns...)
		if !sent && strings.Contains(ns[0].Text, "was not done") {
			sent = true
			r.failStarts(0)
			if err := r.sup.Task(front.Task{Thread: "J1", Text: "still there?"}); err != nil {
				t.Error(err)
			}
		}
	}
	giveUp(t, r)
	if s := r.session(t, "J1"); !sent || strings.HasPrefix(asked, "ERROR") || s.State != StateWaiting || s.Summary != "" {
		t.Fatalf("sent = %v, ask = %q, session = %+v", sent, asked, s)
	}
}

// TestThanksNeedsNoAnswer: words after a result may stay without an answer;
// a job that told nothing yet may not.
func TestThanksNeedsNoAnswer(t *testing.T) {
	job := func(t *testing.T, st Store, first callToolFunc) *rig {
		r := newRig(t, Config{Store: st})
		r.on("buy milk", func(_ *testing.T, n int, _ string, call callTool) {
			if n == 1 {
				first(call)
			}
		})
		r.task(t, front.Task{Thread: "J1", New: true, Text: "buy milk"})
		return r
	}
	stopped := func(r *rig) int {
		n := 0
		for _, x := range r.Notes() {
			if strings.Contains(x.Text, "stopped without a result") {
				n++
			}
		}
		return n
	}
	t.Run("after a result", func(t *testing.T) {
		st := &memStore{m: map[string]SessionView{}}
		r := job(t, st, func(call callTool) { say(call, "Bought.") })
		for range 2 {
			r.task(t, front.Task{Thread: "J1", Text: "thanks"})
		}
		if s := r.session(t, "J1"); stopped(r) != 0 || s.State != StateDone || s.Owed {
			t.Fatalf("notes = %+v, session = %+v", r.Notes(), s)
		}
		if err := r.sup.Close(); err != nil {
			t.Fatal(err)
		}
		again := newRig(t, Config{Store: st})
		again.task(t, front.Task{Thread: "J1", Text: "thanks"})
		if stopped(again) != 0 {
			t.Fatalf("notes after a restart = %+v", again.Notes())
		}
	})
	t.Run("after a question", func(t *testing.T) {
		r := job(t, nil, func(call callTool) { call("brain", "ask", map[string]any{"question": "Which one?"}) })
		r.task(t, front.Task{Thread: "J1", Text: "the blue one"})
		if stopped(r) != 1 {
			t.Fatalf("notes = %+v", r.Notes())
		}
	})
	t.Run("a turn that fails", func(t *testing.T) {
		r := job(t, nil, func(call callTool) { say(call, "Bought.") })
		r.failTurns(2)
		r.task(t, front.Task{Thread: "J1", Text: "and bread"})
		if stopped(r) != 1 {
			t.Fatalf("notes = %+v", r.Notes())
		}
	})
}

type callToolFunc = func(callTool)

// TestFailedTurnIsRetried: what a turn was to do that fails after a good start
// is given again, saying so, unless the operator was told something of it.
func TestFailedTurnIsRetried(t *testing.T) {
	t.Run("then works", func(t *testing.T) {
		st := &memStore{m: map[string]SessionView{}}
		r := newRig(t, Config{Store: st})
		r.on("remind me", remind("call the dentist"))
		r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
		r.failTurns(1)
		r.advance(t, 5*time.Minute)
		if s := r.session(t, "J1"); len(s.Pending) != 1 || s.Retries != 1 || s.RetryAt.IsZero() {
			t.Fatalf("session = %+v", s)
		}
		r.minutes(t, 1)
		env := r.envelopes("J1")
		if len(env) != 3 || !strings.Contains(env[2], failedNotice) || !strings.Contains(env[2], "call the dentist") {
			t.Fatalf("envelopes = %q", env)
		}
		r.advance(t, time.Hour)
		if s := r.session(t, "J1"); len(r.envelopes("J1")) != 3 || len(r.Notes()) != 1 || s.Retries != 0 || s.State != StateDone {
			t.Fatalf("session = %+v, notes = %+v", s, r.Notes())
		}
	})
	t.Run("never works", func(t *testing.T) {
		r := newRig(t, Config{})
		r.on("remind me", remind("call the dentist"))
		r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
		r.failTurns(1 << 30)
		r.advance(t, 5*time.Minute)
		giveUp(t, r)
		r.advance(t, 24*time.Hour)
		n := r.Notes()
		if len(r.envelopes("J1")) != 5 || len(n) != 2 || !strings.Contains(n[1].Text, "call the dentist") || !strings.Contains(n[1].Text, "may already be done") {
			t.Fatalf("turns = %d, notes = %+v", len(r.envelopes("J1")), n)
		}
	})
	t.Run("told already", func(t *testing.T) {
		r := newRig(t, Config{})
		r.on("remind me", func(t *testing.T, n int, text string, call callTool) {
			if n == 1 {
				remind("call the dentist")(t, n, text, call)
				return
			}
			say(call, "Call the dentist.")
			r.failThisTurn()
		})
		r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
		r.advance(t, 5*time.Minute)
		r.advance(t, time.Hour)
		if len(r.envelopes("J1")) != 2 || len(r.Notes()) != 2 {
			t.Fatalf("turns = %q, notes = %+v", r.envelopes("J1"), r.Notes())
		}
	})
	t.Run("another wake meanwhile", func(t *testing.T) {
		r := newRig(t, Config{})
		r.on("remind me", remind("call the dentist"))
		r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
		r.failTurns(1 << 30)
		r.advance(t, 5*time.Minute)
		due := r.session(t, "J1").RetryAt
		if err := r.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: "a report"}); err != nil {
			t.Fatal(err)
		}
		r.quiet(t)
		if s := r.session(t, "J1"); s.Retries != 1 || !s.RetryAt.Equal(due) || len(s.Pending) != 2 {
			t.Fatalf("session = %+v, was due %s", s, due)
		}
	})
}
