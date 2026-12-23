package brain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestStoppedJobSaysWhy: the note of a job that stopped says why in plain
// words, with no error text, and the item keeps the cause.
func TestStoppedJobSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		cause  claudefail.Cause
		resets time.Time
		want   string
	}{
		// t0's zone in the rig is Europe/Vilnius.
		"usage limit": {claudefail.UsageLimit, t0.Add(48 * time.Hour), "because Claude's usage limit is reached and resets on "},
		"sign-in":     {claudefail.SignIn, time.Time{}, "because the Claude sign-in is missing or has expired."},
		"no credit":   {claudefail.NoCredit, time.Time{}, "because the Claude account has no credit left."},
		"service":     {claudefail.Service, time.Time{}, "because Claude's service is overloaded or can't be reached."},
		"anything":    {claudefail.Other, time.Time{}, "because something went wrong."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, Config{})
			r.eng.errs = 2 // the task's turn and its rescue
			r.eng.turnErr = errors.New("raw: API Error 429")
			if tc.cause != claudefail.Other {
				r.eng.turnErr = &claudefail.Error{Cause: tc.cause, ResetsAt: tc.resets, Err: r.eng.turnErr}
			}
			r.task(t, front.Task{Thread: "J1", New: true, Text: "book a table"})
			n := r.Notes()
			if len(n) != 1 || !strings.Contains(n[0].Text, "stopped without a result") || !strings.Contains(n[0].Text, tc.want) ||
				!strings.Contains(n[0].Text, "book a table") || strings.Contains(n[0].Text, "raw:") {
				t.Fatalf("notes %+v", n)
			}
			// Another turn, and the advisor, would only fail again.
			tries, asked := 1, 0
			if tc.cause == claudefail.Other {
				tries, asked = 2, 1
			}
			if len(r.envelopes("J1")) != tries || len(r.of("brain.advice")) != asked {
				t.Errorf("%d turns, %d advices", len(r.envelopes("J1")), len(r.of("brain.advice")))
			}
			problems := r.of("brain.problem")
			if len(problems) == 0 || problems[0].Data.(map[string]any)["cause"] != string(tc.cause) {
				t.Errorf("problem items %+v", problems)
			}
		})
	}
}

// TestFailedTurnIsSettled: after a turn or a start that failed, an item says
// whether the session is tried again at once.
func TestFailedTurnIsSettled(t *testing.T) {
	retries := func(r *rig) (out []bool) {
		for _, it := range r.of("brain.turn_failed") {
			out = append(out, it.Data.(map[string]any)["retry"].(bool))
		}
		return out
	}
	r := newRig(t, Config{})
	r.eng.errs = 2 // the task's turn and its rescue
	r.eng.turnErr = errors.New("boom")
	r.task(t, front.Task{Thread: "J1", New: true, Text: "book a table"})
	if got := retries(r); !slices.Equal(got, []bool{true, false}) {
		t.Errorf("after failed turns: %v", got)
	}

	r = newRig(t, Config{})
	r.on("water the plants", tellAndFinish)
	r.failStarts(-1)
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	for i := 0; i < 10 && len(r.Notes()) == 0; i++ {
		r.advance(t, time.Hour)
	}
	if got := retries(r); len(got) < 2 || !got[0] || got[len(got)-1] {
		t.Errorf("after failed starts: %v", got)
	}
}

// TestStoppedJobMayBePartDone: a turn that acted before it failed is not
// called undone, or the operator has it done twice.
func TestStoppedJobMayBePartDone(t *testing.T) {
	r := newRig(t, Config{})
	sent := 0
	r.eng.failAfter = true // the task's turn, once it has sent the mail
	r.eng.scripts["email Anna"] = func(*testing.T, int, string, func(string, string, map[string]any) string) {
		sent++
		r.eng.mu.Lock()
		r.eng.errs = 1 // and the rescue
		r.eng.mu.Unlock()
	}
	r.task(t, front.Task{Thread: "J1", New: true, Text: "email Anna that I'm late"})
	n := r.Notes()
	if sent != 1 || len(n) != 1 {
		t.Fatalf("sent %d, notes %+v", sent, n)
	}
	const want = "It isn't finished, and part of it may already be done: check before asking for it again."
	if !strings.Contains(n[0].Text, want) || strings.Contains(n[0].Text, "was not done") {
		t.Errorf("note %q", n[0].Text)
	}
}

// TestStartFailureKeepsCause: a session that did not start records the cause
// of the failure, as a turn that failed does.
func TestStartFailureKeepsCause(t *testing.T) {
	r := newRig(t, Config{})
	r.on("water the plants", tellAndFinish)
	r.eng.mu.Lock()
	r.eng.startErrs = 1
	r.eng.startErr = &claudefail.Error{Cause: claudefail.NotInstalled, Err: errors.New("claude: not found")}
	r.eng.mu.Unlock()
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	problems := r.of("brain.problem")
	if len(problems) == 0 {
		t.Fatal("no brain.problem")
	}
	if d := problems[0].Data.(map[string]any); d["cause"] != string(claudefail.NotInstalled) {
		t.Errorf("problem %+v, want cause %q", d, claudefail.NotInstalled)
	}
}

// TestNeverStartedSaysNotDone: a job whose session never had a turn did
// nothing, so its note doesn't say that part of it may be done.
func TestNeverStartedSaysNotDone(t *testing.T) {
	r := newRig(t, Config{})
	r.on("water the plants", tellAndFinish)
	r.failStarts(-1)
	r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
	for i := 0; i < 10 && len(r.Notes()) == 0; i++ {
		r.advance(t, time.Hour) // the rescue's start fails too, after its retry
	}
	n := r.Notes()
	if len(n) != 1 {
		t.Fatalf("notes %+v", n)
	}
	if !strings.Contains(n[0].Text, "It was not done.") || strings.Contains(n[0].Text, "may already be done") {
		t.Errorf("note %q", n[0].Text)
	}
}

// TestCutFirstTurnMayBePartDone: a first turn that a kill cut, or that
// outlived Close, is counted by nothing but may have sent the mail, so the job
// is not called undone, over a second restart too.
func TestCutFirstTurnMayBePartDone(t *testing.T) {
	for name, tc := range map[string]struct{ kill, twice bool }{
		"killed":                    {kill: true},
		"outlived close":            {},
		"killed, restarted twice":   {kill: true, twice: true},
		"outlived, restarted twice": {twice: true},
	} {
		t.Run(name, func(t *testing.T) {
			old := restartWait
			restartWait = 50 * time.Millisecond
			t.Cleanup(func() { restartWait = old })
			st := &memStore{m: map[string]SessionView{}}
			r := newRig(t, Config{Store: st})
			release, started := make(chan struct{}), make(chan struct{})
			r.on("email Anna", func(*testing.T, int, string, func(string, string, map[string]any) string) {})
			r.eng.block = func(context.Context, string) {
				close(started)
				<-release // the mail is on its way
			}
			t.Cleanup(func() { close(release) })
			if err := r.sup.Task(front.Task{Thread: "J1", New: true, Text: "email Anna that I'm late"}); err != nil {
				t.Fatal(err)
			}
			<-started
			if tc.kill {
				waitSaved(t, st, "J1", func(v SessionView) bool { return v.State == StateActive })
				st = &memStore{m: map[string]SessionView{"J1": st.get("J1")}} // as the kill left it
			} else if err := r.sup.Close(); err != nil {
				t.Fatal(err)
			}
			if v := st.get("J1"); v.Turns != 0 {
				t.Fatalf("saved: %+v", v)
			}
			// Docker is still down after the restart.
			down := func() *fakeEngine {
				return &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}, startErrs: -1}
			}
			if tc.twice {
				// Stopped again while that start still hangs.
				eng, hanging, free := down(), make(chan struct{}), make(chan struct{})
				var once sync.Once
				eng.onStart = func(int) {
					once.Do(func() { close(hanging) })
					<-free
				}
				again := newRigWith(t, Config{Store: st}, eng)
				t.Cleanup(func() { close(free) })
				<-hanging
				if err := again.sup.Close(); err != nil {
					t.Fatal(err)
				}
				if v := st.get("J1"); v.Turns != 1 {
					t.Fatalf("saved after the first restart: %+v", v)
				}
			}
			r2 := newRigWith(t, Config{Store: st}, down())
			for i := 0; i < 10 && len(r2.Notes()) == 0; i++ {
				r2.advance(t, time.Hour)
			}
			n := r2.Notes()
			if len(n) != 1 {
				t.Fatalf("notes %+v", n)
			}
			if !strings.Contains(n[0].Text, "may already be done") || strings.Contains(n[0].Text, "was not done") {
				t.Errorf("note %q", n[0].Text)
			}
		})
	}
}

// TestDroppedWakesAreRecorded: words of the operator that go to no turn, as
// they were told that the job stopped, are named by a brain.dropped: after a
// restart nothing gives them again. When too much waits, the oldest of the
// others goes, however old the operator's words are: those get their turn.
func TestDroppedWakesAreRecorded(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		starts    int // how many fail
		more      int // wakes beside the message
		gone      string
	}{
		{"told", toldNotDone, -1, 0, "delete the old backups"},
		{"as many as are kept", "", 1, maxUnseen, ""},
		{"too many", tooMany, 1, maxUnseen + 1, "still waiting 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, Config{})
			r.on("water the plants", tellAndFinish)
			r.on("still waiting", tellAndFinish)
			r.task(t, front.Task{Thread: "J1", New: true, Text: "water the plants"})
			if n := len(r.of("brain.dropped")); n != 0 {
				t.Fatalf("%d dropped by a job that went well", n)
			}
			r.failStarts(tc.starts)
			r.sup.Batch(func() {
				if err := r.sup.Task(front.Task{Thread: "J1", Text: "delete the old backups"}); err != nil {
					t.Error(err)
				}
				for i := range tc.more {
					if err := r.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: fmt.Sprint("still waiting ", i)}); err != nil {
						t.Error(err)
					}
				}
			})
			r.quiet(t)
			if tc.more > 0 {
				turns := r.of("brain.turn")
				if env := turns[len(turns)-1].Data.(map[string]any)["envelope"].(string); len(turns) != 2 || !strings.Contains(env, "delete the old backups") {
					t.Errorf("%d turns, the last with %q", len(turns), env)
				}
			}
			for i := 0; i < 10 && len(r.of("brain.dropped")) == 0; i++ {
				r.advance(t, time.Hour)
			}
			if tc.gone == "" {
				if d := r.of("brain.dropped"); len(d) != 0 {
					t.Errorf("dropped %+v", d)
				}
				return
			}
			var id string
			for _, it := range r.of("brain.wake") {
				if w := it.Data.(Wake); w.Text == tc.gone {
					id = w.ID
				}
			}
			dropped := r.of("brain.dropped")
			if len(dropped) != 1 || id == "" {
				t.Fatalf("dropped %+v, the wake %q", dropped, id)
			}
			d := dropped[0].Data.(map[string]any)
			if ids := d["wakes"].([]string); len(ids) != 1 || ids[0] != id || d["why"] != tc.why || dropped[0].Thread != "J1" {
				t.Errorf("dropped %+v, want %s: %s", dropped[0], id, tc.why)
			}
		})
	}
}
