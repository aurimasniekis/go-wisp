package brain

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// remind is a script whose first turn sets a timer 5 minutes on.
func remind(what string) script {
	return func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "wake_at", map[string]any{"in_minutes": 5, "note": what})
			call("brain", "note", map[string]any{"kind": "tell", "text": "I will."})
		}
	}
}

// reminder starts J1, which is to be reminded in 5 minutes, and lets the
// reminder's start fail with every start after it.
func reminder(t *testing.T, cfg Config) *rig {
	t.Helper()
	r := newRig(t, cfg)
	r.on("remind me", remind("call the dentist"))
	r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
	r.failStarts(-1)
	r.advance(t, 5*time.Minute)
	return r
}

// giveUp runs the retries of a reminder that just failed.
func giveUp(t *testing.T, r *rig) {
	t.Helper()
	for _, d := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute} {
		r.advance(t, d)
	}
}

func TestRetryFailsOnce(t *testing.T) {
	r := reminder(t, Config{})
	r.failStarts(0)
	r.advance(t, 59*time.Second)
	if n := r.brainStarts(); n != 2 {
		t.Fatalf("%d starts before the retry is due, want 2", n)
	}
	r.advance(t, time.Second)
	if env := r.envelopes("J1"); len(env) != 2 || !strings.Contains(env[1], "call the dentist") {
		t.Fatalf("envelopes = %q", env)
	}
	r.advance(t, time.Hour)
	if s := r.session(t, "J1"); r.brainStarts() != 3 || len(r.Notes()) != 1 || s.State != StateDone || len(s.Pending) != 0 {
		t.Fatalf("starts = %d, session = %+v, notes = %+v", r.brainStarts(), s, r.Notes())
	}
}

func TestRetryKeepsFailing(t *testing.T) {
	r := reminder(t, Config{})
	giveUp(t, r)
	r.advance(t, 24*time.Hour)
	if n := r.brainStarts(); n != 5 {
		t.Fatalf("%d starts, want 5 (the task, the reminder, 3 retries)", n)
	}
	notes := r.Notes()
	if len(notes) != 2 || !strings.Contains(notes[1].Text, "call the dentist") || !strings.Contains(notes[1].Text, "because something went wrong") || notes[1].Thread != "J1" {
		t.Fatalf("notes = %+v", notes)
	}
	s := r.session(t, "J1")
	if s.State != StateDone || len(s.Pending) != 0 || s.Summary == "" {
		t.Fatalf("session = %+v", s)
	}
	end := r.of("brain.end")
	if len(end) != 1 || data(t, end[0])["outcome"] != OutcomeFailed {
		t.Fatalf("brain.end = %+v", end)
	}

	// Reopened and successful, it no longer reads as failed.
	r.failStarts(0)
	r.on("remind me", tellAndFinish) // replaces the reminder's script
	r.task(t, front.Task{Thread: "J1", Text: "again"})
	end = r.of("brain.end")
	if s := r.session(t, "J1"); s.Summary != "done" || len(end) != 2 || data(t, end[1])["outcome"] != nil {
		t.Fatalf("session = %+v, brain.end = %+v", s, data(t, end[len(end)-1]))
	}
}

// TestRetryReopenClears: a reopened run that ends by itself keeps nothing of
// the failure.
func TestRetryReopenClears(t *testing.T) {
	r := reminder(t, Config{})
	giveUp(t, r)
	r.failStarts(0)
	r.task(t, front.Task{Thread: "J1", Text: "again"})
	end := r.of("brain.end")
	if s := r.session(t, "J1"); s.State != StateDone || s.Summary != "" || data(t, end[len(end)-1])["outcome"] != nil {
		t.Fatalf("session = %+v", s)
	}
}

// TestRetryKeepsHolds: after the last retry a session that holds something
// goes on holding it; only the wakes it was not given are dropped.
func TestRetryKeepsHolds(t *testing.T) {
	r := newRig(t, Config{})
	r.on("watch the backups", func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "subscribe", map[string]any{"subject": "evt.backup.*", "repeat": true, "note": "tell if one fails"})
			call("brain", "note", map[string]any{"kind": "tell", "text": "Watching."})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "watch the backups"})
	r.failStarts(-1)
	r.sup.OnEvent(Event{Subject: "evt.backup.first", At: r.clock.Now()})
	r.quiet(t)
	giveUp(t, r)
	s := r.session(t, "J1")
	if s.State != StateIdle || len(s.Subs) != 1 || len(s.Pending) != 0 {
		t.Fatalf("session = %+v", s)
	}
	if n := r.Notes(); len(n) != 2 || !strings.Contains(n[1].Text, "tell if one fails") {
		t.Fatalf("notes = %+v", n)
	}
	// The next event is a new thing to do, with its own retries.
	r.sup.OnEvent(Event{Subject: "evt.backup.second", At: r.clock.Now()})
	r.quiet(t)
	r.failStarts(0)
	r.advance(t, time.Minute)
	if env := r.envelopes("J1"); len(env) != 2 || !strings.Contains(env[1], "evt.backup.second") || strings.Contains(env[1], "evt.backup.first") {
		t.Fatalf("envelopes = %q", env)
	}
}

func TestRetryExpiredQuestion(t *testing.T) {
	r := newRig(t, Config{})
	r.on("book a table", func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "ask", map[string]any{"question": "For two?", "default": "yes"})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "book a table"})
	r.failStarts(-1)
	r.advance(t, 30*time.Minute)
	giveUp(t, r)
	if n := r.Notes(); len(n) != 2 || !strings.Contains(n[1].Text, "For two?") {
		t.Fatalf("notes = %+v", n)
	}
}

// TestRetryExtraWake: a wake that arrives during a wait starts the session,
// and a failure then neither counts as a retry nor puts the next one off.
func TestRetryExtraWake(t *testing.T) {
	r := reminder(t, Config{})
	for range 5 {
		r.clock.Advance(10 * time.Second)
		if err := r.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: "still here"}); err != nil {
			t.Fatal(err)
		}
		r.quiet(t)
	}
	if n := r.brainStarts(); n != 7 || len(r.Notes()) != 1 {
		t.Fatalf("starts = %d, notes = %+v", n, r.Notes())
	}
	r.advance(t, 10*time.Second) // a minute after the first failure
	r.advance(t, 5*time.Minute)
	r.advance(t, 15*time.Minute)
	if n := r.brainStarts(); n != 10 || len(r.Notes()) != 2 {
		t.Fatalf("starts = %d, notes = %+v", n, r.Notes())
	}
}

// TestRetryNewMessage: a message starts the session, which gets the
// reminder, and no retry follows.
func TestRetryNewMessage(t *testing.T) {
	r := reminder(t, Config{})
	r.failStarts(0)
	r.on("remind me", tellAndFinish) // replaces the reminder's script
	r.task(t, front.Task{Thread: "J1", Text: "are you there?"})
	r.advance(t, time.Hour)
	env := r.envelopes("J1")
	if len(env) != 2 || !strings.Contains(env[1], "call the dentist") || r.brainStarts() != 3 {
		t.Fatalf("starts = %d, envelopes = %q", r.brainStarts(), env)
	}
}

// TestRetryNewMessageFails: a message that fails too is answered as before,
// and the reminder's retries begin again.
func TestRetryNewMessageFails(t *testing.T) {
	r := reminder(t, Config{})
	r.advance(t, time.Minute)
	r.task(t, front.Task{Thread: "J1", Text: "are you there?"})
	if n := r.Notes(); len(n) != 2 || !strings.Contains(n[1].Text, "stopped without a result") {
		t.Fatalf("notes = %+v", n)
	}
	before := r.brainStarts()
	giveUp(t, r)
	if n := r.brainStarts() - before; n != 3 {
		t.Fatalf("%d retries after the message, want 3", n)
	}
	if n := r.Notes(); len(n) != 3 || !strings.Contains(n[2].Text, "call the dentist") || strings.Contains(n[2].Text, "are you there") {
		t.Fatalf("notes = %+v", n)
	}
}

// TestRetryStopped: a session that ends during a wait is not tried again.
func TestRetryStopped(t *testing.T) {
	r := reminder(t, Config{})
	r.failStarts(0)
	r.on("remind me", tellAndFinish) // replaces the reminder's script
	r.task(t, front.Task{Thread: "J1", Text: "never mind"})
	r.advance(t, time.Hour)
	if s := r.session(t, "J1"); r.brainStarts() != 3 || s.State != StateDone || len(s.Pending) != 0 {
		t.Fatalf("starts = %d, session = %+v", r.brainStarts(), s)
	}
}

// TestRetryMessageDuringLastRetry: the session is not ended under a wake
// that waits for its turn.
func TestRetryWakeDuringLastRetry(t *testing.T) {
	r := reminder(t, Config{})
	r.eng.onStart = func(n int) {
		if n != 5 {
			return
		}
		if err := r.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: "one more thing"}); err != nil {
			t.Error(err)
		}
	}
	giveUp(t, r)
	if s := r.session(t, "J1"); s.State != StateIdle || len(s.Pending) != 1 || len(r.Notes()) != 2 {
		t.Fatalf("session = %+v, notes = %+v", s, r.Notes())
	}
	r.failStarts(0)
	r.advance(t, time.Minute)
	if env := r.envelopes("J1"); len(env) != 2 || !strings.Contains(env[1], "one more thing") || strings.Contains(env[1], "call the dentist") {
		t.Fatalf("envelopes = %q", env)
	}
}

// TestRetryRestart: a restart keeps the count and the time of the next
// retry, and the reminder runs once.
func TestRetryRestart(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := reminder(t, Config{Store: st})
	r.advance(t, time.Minute) // retry 1 fails: the next is 5 minutes on
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}

	again := newRig(t, Config{Store: st})
	again.clock.Advance(r.clock.Now().Sub(t0))
	again.failStarts(-1)
	again.advance(t, 4*time.Minute)
	if n := again.brainStarts(); n != 0 {
		t.Fatalf("%d starts before the retry is due", n)
	}
	again.advance(t, time.Minute) // retry 2
	again.advance(t, 15*time.Minute)
	again.advance(t, time.Hour)
	if n := again.brainStarts(); n != 2 {
		t.Fatalf("%d starts after the restart, want the 2 retries left", n)
	}
	if n := again.Notes(); len(n) != 1 || !strings.Contains(n[0].Text, "call the dentist") || strings.Count(n[0].Text, "call the dentist") != 1 {
		t.Fatalf("notes = %+v", n)
	}
}

func TestRetryRestartThenWorks(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := reminder(t, Config{Store: st})
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	// Down past the retry's time: it fires once, at once.
	again := newRig(t, Config{Store: st})
	again.advance(t, time.Hour)
	again.advance(t, time.Hour)
	env := again.envelopes("J1")
	if len(env) != 1 || strings.Count(env[0], "call the dentist") != 1 || again.brainStarts() != 1 {
		t.Fatalf("starts = %d, envelopes = %q", again.brainStarts(), env)
	}
}

// TestRetryKilledMidStart: what a start in flight was to give the session is
// saved, so a killed wisp has it again.
func TestRetryKilledMidStart(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := reminder(t, Config{Store: st})
	var saved SessionView
	r.eng.onStart = func(int) {
		if err := r.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: "meanwhile"}); err != nil {
			t.Error(err)
		}
		r.eng.onStart = nil
		deadline := time.Now().Add(5 * time.Second)
		for saved = st.get("J1"); len(saved.Pending) < 2 || saved.State != StateActive; saved = st.get("J1") {
			if time.Now().After(deadline) {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	r.advance(t, time.Minute)
	if len(saved.Pending) != 2 || saved.Pending[0].Note != "call the dentist" {
		t.Fatalf("saved = %+v", saved)
	}
}

// TestRetryManySessions: sessions that failed together start one by one when
// the engine works again, and each that can't gets one note.
func TestRetryManySessions(t *testing.T) {
	for _, works := range []bool{true, false} {
		t.Run(fmt.Sprint("works=", works), func(t *testing.T) {
			r := newRig(t, Config{})
			r.on("remind me", remind("call the dentist"))
			const n = 6
			for i := range n {
				r.task(t, front.Task{Thread: fmt.Sprint("J", i), New: true, Text: "remind me"})
			}
			r.failStarts(-1)
			r.advance(t, 5*time.Minute)
			if works {
				r.failStarts(0)
			}
			before := r.brainStarts()
			r.advance(t, time.Minute)
			for i := 1; i < n; i++ {
				if got := r.brainStarts() - before; got != i {
					t.Fatalf("%d starts after %d steps", got, i)
				}
				r.advance(t, retrySpacing)
			}
			// Run's clock: what is left comes due on its own.
			for range 500 {
				next, ok := r.sup.NextDue()
				if !ok {
					break
				}
				r.advance(t, max(next.Sub(r.clock.Now()), 0))
			}
			notes := map[string]int{}
			for _, note := range r.Notes() {
				if note.Text != "I will." {
					notes[note.Thread]++
				}
			}
			want := 0
			if !works {
				want = 1
			}
			for i := range n {
				if th := fmt.Sprint("J", i); notes[th] != want {
					t.Errorf("%s: %d notes, want %d", th, notes[th], want)
				}
			}
			if _, ok := r.sup.NextDue(); ok {
				t.Error("something is still due")
			}
		})
	}
}

// TestRestoreSpreads: the wakes a restart gives again start one session at a
// time.
func TestRestoreSpreads(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	for i := range 3 {
		th := fmt.Sprint("J", i)
		st.m[th] = SessionView{Thread: th, Purpose: "job " + th, Origin: OriginFront, State: StateActive, Started: t0.Add(time.Duration(i)),
			Pending: []Wake{{ID: "w" + th, Origin: OriginSchedule, Thread: th, Note: "note " + th}}}
	}
	r := newRig(t, Config{Store: st})
	r.quiet(t)
	for i := 1; i <= 3; i++ {
		if n := r.brainStarts(); n != i {
			t.Fatalf("%d starts, want %d", n, i)
		}
		r.advance(t, retrySpacing)
	}
	for i := range 3 {
		th := fmt.Sprint("J", i)
		if env := r.envelopes(th); len(env) != 1 || !strings.Contains(env[0], "note "+th) || !strings.Contains(env[0], "cut short") {
			t.Fatalf("%s: envelopes = %q", th, env)
		}
	}
}

// TestRetryRoutine: a routine run is retried like any other, ends when the
// last retry fails, and the next one is on schedule.
func TestRetryRoutine(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	cfg := Config{Store: st, Routines: []Routine{{ID: "morning", Cron: "0 9 * * *", Description: "say the weather"}}}
	r := newRig(t, cfg)
	r.failStarts(-1)
	r.advance(t, time.Hour)
	giveUp(t, r)
	s := r.sup.Sessions()
	if len(s) != 1 || s[0].State != StateDone || len(s[0].Pending) != 0 || r.brainStarts() != 4 {
		t.Fatalf("starts = %d, sessions = %+v", r.brainStarts(), s)
	}
	if n := r.Notes(); len(n) != 1 || !strings.Contains(n[0].Text, "say the weather") {
		t.Fatalf("notes = %+v", n)
	}
	r.failStarts(1)
	r.advance(t, 24*time.Hour)
	r.advance(t, time.Minute)
	s = r.sup.Sessions()
	if len(s) != 2 || r.brainStarts() != 6 || len(r.envelopes(s[1].Thread)) != 1 || len(r.Notes()) != 1 {
		t.Fatalf("starts = %d, sessions = %+v, notes = %+v", r.brainStarts(), s, r.Notes())
	}
}

// TestRetryRuns: with Run driving the clock, a retry fires by itself.
func TestRetryRuns(t *testing.T) {
	r := reminder(t, Config{})
	r.failStarts(0)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.sup.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for len(r.envelopes("J1")) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("no retry")
		}
		r.clock.Advance(time.Minute)
		time.Sleep(time.Millisecond)
	}
}

// TestRetryKilledMidTurn: once a retry's turn has its process, a killed wisp
// doesn't give its wakes again as if nothing had run.
func TestRetryKilledMidTurn(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := reminder(t, Config{Store: st})
	r.failStarts(0)
	var saved SessionView
	r.eng.block = func(context.Context, string) {
		deadline := time.Now().Add(5 * time.Second)
		for saved = st.get("J1"); saved.State != StateActive || len(saved.Pending) != 0; saved = st.get("J1") {
			if time.Now().After(deadline) {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	r.advance(t, time.Minute)
	if saved.State != StateActive || !saved.RetryAt.IsZero() || saved.Retries != 0 || len(saved.Pending) != 0 {
		t.Fatalf("saved during the turn: %+v", saved)
	}
}

// TestRetryTickAfterFailedStart: a tick between a failed start and the end
// of the session's run doesn't cancel the retry that is due.
func TestRetryTickAfterFailedStart(t *testing.T) {
	r := newRig(t, Config{})
	r.on("remind me", remind("call the dentist"))
	r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
	r.failStarts(1)
	// A note in the outbox of the failing turn calls OnNote in that window.
	r.eng.onStart = func(int) {
		r.eng.onStart = nil
		r.sup.mu.Lock()
		defer r.sup.mu.Unlock()
		ss := r.sup.sessions["J1"]
		ss.outbox = append(ss.outbox, front.Note{Thread: "J1", Text: "window"})
	}
	onNote := r.sup.cfg.OnNote
	r.sup.cfg.OnNote = func(ns ...front.Note) {
		if ns[0].Text == "window" {
			r.clock.Advance(retryDelays[0]) // past the retry's time, however late the tick is
			r.sup.Tick()
			return
		}
		onNote(ns...)
	}
	r.advance(t, 5*time.Minute)
	if env := r.envelopes("J1"); r.brainStarts() != 3 || len(env) != 2 || !strings.Contains(env[1], "call the dentist") {
		t.Fatalf("starts = %d, envelopes = %q, session = %+v", r.brainStarts(), env, r.session(t, "J1"))
	}
}

// TestRetryAPIMessage: a message from the API stops the retries, and they
// begin again when its start fails too.
func TestRetryAPIMessage(t *testing.T) {
	r := reminder(t, Config{})
	r.advance(t, time.Minute) // retry 1 fails
	if err := r.sup.Wake(Wake{Origin: OriginAPI, Thread: "J1", Text: "are you there?"}); err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
	before := r.brainStarts()
	giveUp(t, r)
	if n := r.brainStarts() - before; n != 3 {
		t.Fatalf("%d retries after the message, want 3", n)
	}
}

// waitingFor is a stored session that waits for a retry.
func waitingFor(at time.Time) SessionView {
	return SessionView{Thread: "J1", Purpose: "job", Origin: OriginFront, State: StateIdle, Started: t0, Retries: 1, RetryAt: at,
		Pending: []Wake{{ID: "w1", Origin: OriginSchedule, Thread: "J1", Note: "call the dentist"}}}
}

// TestRetryRestoreCapped: a saved retry time further ahead than the longest
// delay (the clock was set back) is brought down to it.
func TestRetryRestoreCapped(t *testing.T) {
	r := newRig(t, Config{Store: &memStore{m: map[string]SessionView{"J1": waitingFor(t0.Add(24 * time.Hour))}}})
	r.quiet(t)
	r.advance(t, 15*time.Minute-time.Second)
	if n := r.brainStarts(); n != 0 {
		t.Fatalf("%d starts before the capped time", n)
	}
	r.advance(t, time.Second)
	if env := r.envelopes("J1"); len(env) != 1 || !strings.Contains(env[0], "call the dentist") {
		t.Fatalf("envelopes = %q", env)
	}
}

// TestRetryRestoreCutTurn: a session saved during a turn that ran while a
// retry waited is cut short: it starts at once and hears of it.
func TestRetryRestoreCutTurn(t *testing.T) {
	v := waitingFor(t0.Add(10 * time.Minute))
	v.State = StateActive
	r := newRig(t, Config{Store: &memStore{m: map[string]SessionView{"J1": v}}})
	r.quiet(t)
	env := r.envelopes("J1")
	if len(env) != 1 || !strings.Contains(env[0], "cut short") || !strings.Contains(env[0], "call the dentist") {
		t.Fatalf("envelopes = %q", env)
	}
}

// TestRetryRestoreWorkers: a session that waits for a retry and lost workers
// with the restart hears of both at the retry's time.
func TestRetryRestoreWorkers(t *testing.T) {
	v := waitingFor(t0.Add(10 * time.Minute))
	v.Workers = []string{"w-9"}
	r := newRig(t, Config{Store: &memStore{m: map[string]SessionView{"J1": v}}})
	r.quiet(t)
	r.advance(t, 10*time.Minute-time.Second)
	if n := r.brainStarts(); n != 0 {
		t.Fatalf("%d starts before the retry is due", n)
	}
	r.advance(t, time.Second)
	env := r.envelopes("J1")
	if len(env) != 1 || strings.Count(env[0], "call the dentist") != 1 || !strings.Contains(env[0], "stopped your workers (w-9)") {
		t.Fatalf("envelopes = %q", env)
	}
}

// TestRestoreOperatorFirst: after a restart the operator's message doesn't
// wait behind the other sessions.
func TestRestoreOperatorFirst(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	const n = 12
	for i := range n {
		th := fmt.Sprint("J", i)
		w := Wake{ID: "w" + th, Origin: OriginSchedule, Thread: th, Note: "note " + th}
		if i == n-1 {
			w.Origin, w.Note, w.Text = OriginFront, "", "are you there?"
		}
		st.m[th] = SessionView{Thread: th, Purpose: "job " + th, Origin: OriginFront, State: StateActive,
			Started: t0.Add(time.Duration(i)), Pending: []Wake{w}}
	}
	// KeepWarm: the message's rescue turn runs without another start.
	r := newRig(t, Config{Store: st, KeepWarm: true})
	r.quiet(t)
	if env := r.envelopes("J11"); len(env) == 0 || !strings.Contains(env[0], "are you there?") || r.brainStarts() != 2 {
		t.Fatalf("starts = %d, envelopes = %q", r.brainStarts(), env)
	}
	for i := 3; i <= n; i++ {
		r.advance(t, retrySpacing)
		if got := r.brainStarts(); got != i {
			t.Fatalf("%d starts, want %d", got, i)
		}
	}
}

// TestRetryEndedSession: a session that ends keeps no retry.
func TestRetryEndedSession(t *testing.T) {
	r := reminder(t, Config{})
	r.sup.mu.Lock()
	r.sup.endSession(r.sup.sessions["J1"])
	r.sup.mu.Unlock()
	if s := r.session(t, "J1"); s.Retries != 0 || !s.RetryAt.IsZero() {
		t.Fatalf("session = %+v", s)
	}
}
