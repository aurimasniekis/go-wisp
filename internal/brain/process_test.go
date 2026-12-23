package brain

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestYesLastsAsLongAsItsProcess: claude can fail to write its transcript and
// still report a good turn, so a later process may resume without the
// operator's last words. Their yes counts only while the process that got it
// runs.
func TestYesLastsAsLongAsItsProcess(t *testing.T) {
	for _, tc := range []struct {
		name  string
		warm  bool // the process is kept between turns
		fail  bool // the later turn fails once
		later bool // the yes still counts in the later turn
	}{
		{"a new process", false, false, false},
		{"the same process", true, false, true},
		{"the same process, then a failed turn", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLostRigWith(t, Config{KeepWarm: tc.warm}, "p1")
			say := l.say
			l.say = func(string, callFunc) bool { return true } // it does not decide
			l.answer(t, "yes")
			l.say, l.got = say, nil
			if tc.fail {
				l.failTurns(1)
				l.outside(t) // nobody is owed anything: no rescue
			}
			l.outside(t)
			if tc.later {
				if len(l.got) != 1 || l.got[0] != allowedOnce {
					t.Fatalf("decide_permission = %q", l.got)
				}
				return
			}
			l.refused(t)
			env := l.turns[len(l.turns)-1]
			if !strings.Contains(env, `request="p1"`) || !strings.Contains(env, noLonger) {
				t.Errorf("envelope = %q", env)
			}
			// Asked once more, their next words count, the first time.
			l.say = func(_ string, call callFunc) bool {
				askAbout(call, "Once more: go ahead?", "p1")
				l.say = nil
				return true
			}
			l.outside(t)
			l.got = nil
			l.answer(t, "yes")
			if len(l.got) != 1 || l.got[0] != allowedOnce {
				t.Errorf("after asking again: %q", l.got)
			}
		})
	}
}

// TestYesAfterAFailedStart: no process had the words yet, so the first one
// that gets them may go by them.
func TestYesAfterAFailedStart(t *testing.T) {
	l := newLostRig(t, "p1")
	l.failStarts(1)
	l.answer(t, "yes")
	if len(l.got) != 1 || l.got[0] != allowedOnce {
		t.Fatalf("decide_permission = %q, turns = %q", l.got, l.turns)
	}
}

// TestOnlyTheCutTurnIsGivenAsAgain: after a restart, words that only waited
// behind the cut turn are new to the session.
func TestOnlyTheCutTurnIsGivenAsAgain(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	started := make(chan struct{})
	var once sync.Once
	r.eng.block = func(ctx context.Context, _ string) {
		once.Do(func() { close(started) })
		<-ctx.Done()
	}
	r.give(t, front.Task{New: true, Thread: "th-1", Text: "pay the bill", Said: "pay the bill", At: r.clock.Now()})
	<-started
	r.give(t, front.Task{Thread: "th-1", Text: "and the rent", Said: "and the rent", At: r.clock.Now()})
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	r2 := newRig(t, Config{Store: st})
	r2.quiet(t)
	turns := r2.envelopes("th-1")
	if len(turns) == 0 || !marked(turns[0], "pay the bill") || !strings.Contains(turns[0], ">and the rent</wake>") || marked(turns[0], "and the rent") {
		t.Fatalf("after the restart: %q", turns)
	}
}

// TestCutStartIsNotGivenAsAgain: a turn cut before its process was there had
// no words.
func TestCutStartIsNotGivenAsAgain(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	started := make(chan struct{})
	r.eng.onStart = func(int) {
		close(started)
		<-r.sup.ctx.Done()
	}
	r.eng.startErrs = -1 // as a start that is cancelled
	r.give(t, front.Task{New: true, Thread: "th-1", Text: "pay the bill", Said: "pay the bill", At: r.clock.Now()})
	<-started
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	r2 := newRig(t, Config{Store: st})
	r2.quiet(t)
	turns := r2.envelopes("th-1")
	if len(turns) == 0 || !strings.Contains(turns[0], ">pay the bill</wake>") || marked(turns[0], "pay the bill") {
		t.Fatalf("after the restart: %q", turns)
	}
}
