package brain

import (
	"errors"
	"strings"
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
			problems := r.of("brain.problem")
			if len(problems) == 0 || problems[0].Data.(map[string]any)["cause"] != string(tc.cause) {
				t.Errorf("problem items %+v", problems)
			}
		})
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
