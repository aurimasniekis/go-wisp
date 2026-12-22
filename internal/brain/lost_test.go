package brain

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

const refusal = "no, never"

// lostRig is a job whose session asked about p1, and about p2 too when two,
// and whose operator was shown the question. Each later turn tries to allow
// what waits, unless say does something else.
type lostRig struct {
	*rig
	fw    *fakeWorkers
	turns []string // the envelopes of the turns after the question
	got   []string // what decide_permission said in them
	say   func(text string, call callFunc) bool
}

func newLostRig(t *testing.T, requests ...string) *lostRig {
	t.Helper()
	l := &lostRig{}
	asked := false
	l.rig, l.fw = deployRig(t, Config{}, func(text string, call callFunc) {
		if !asked {
			asked = !strings.HasPrefix(askAbout(call, "It wants to deploy. Go ahead?", requests...), "ERROR")
			return
		}
		l.turns = append(l.turns, text)
		if l.say != nil && l.say(text, call) {
			return
		}
		for _, p := range requests {
			l.got = append(l.got, allowPerm(call, p))
		}
	})
	l.sup.Batch(func() {
		for _, p := range requests {
			l.fw.ask("w-1", perm(l.rig, p))
		}
	})
	l.quiet(t)
	if q := l.session(t, "J1").Question; q == nil || q.Shown.IsZero() {
		t.Fatalf("no question shown: %+v", l.session(t, "J1"))
	}
	l.turns, l.got = nil, nil
	return l
}

func (l *lostRig) failTurns(n int) {
	l.eng.mu.Lock()
	l.eng.errs = n
	l.eng.mu.Unlock()
}

// outside wakes the job with something that is not the operator's words.
func (l *lostRig) outside(t *testing.T) {
	t.Helper()
	if err := l.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: "still waiting"}); err != nil {
		t.Fatal(err)
	}
	l.quiet(t)
}

// refused checks that every try to allow was refused because words were lost.
func (l *lostRig) refused(t *testing.T) {
	t.Helper()
	if len(l.got) == 0 {
		t.Fatal("no turn tried")
	}
	for _, out := range l.got {
		if !strings.Contains(out, "was lost") {
			t.Errorf("decide_permission = %q", out)
		}
	}
	if len(l.fw.decided) != 0 {
		t.Errorf("decided = %v", l.fw.decided)
	}
}

// TestLostWordsAreGivenAgain: the turn that carries "no, never" fails, and the
// rescue turn has the words.
func TestLostWordsAreGivenAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(l *lostRig)
	}{
		{"turn", func(l *lostRig) { l.failTurns(1) }},
		{"one start", func(l *lostRig) { l.failStarts(1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLostRig(t, "p1")
			l.say = func(string, callFunc) bool { return true } // it reads "no"
			tc.fail(l)
			l.answer(t, refusal)
			if len(l.turns) != 1 || !strings.Contains(l.turns[0], refusal) || !strings.Contains(l.turns[0], `origin="rescue"`) {
				t.Fatalf("turns = %q", l.turns)
			}
			if s := l.session(t, "J1"); len(s.Pending) != 0 {
				t.Errorf("pending = %+v", s.Pending)
			}
		})
	}
}

// TestLostWordsAllowNothing: where the words are not given again, the answered
// requests are to be asked about once more.
func TestLostWordsAllowNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		lose func(t *testing.T, l *lostRig)
	}{
		{"the rescue fails too", func(t *testing.T, l *lostRig) {
			l.failTurns(2)
			l.answer(t, refusal)
		}},
		{"the rescue's start fails", func(t *testing.T, l *lostRig) {
			l.failStarts(-1)
			l.answer(t, refusal)
			l.failStarts(0)
		}},
		{"rescued before", func(t *testing.T, l *lostRig) {
			say := l.say
			l.say = func(string, callFunc) bool { return true }
			l.failTurns(1)
			l.answer(t, "yes")
			l.say = say
			l.failTurns(1)
			l.answer(t, refusal)
		}},
		{"more wakes than are kept", func(t *testing.T, l *lostRig) {
			say := l.say
			l.say = func(string, callFunc) bool { return true }
			l.failStarts(1)
			l.clock.Advance(time.Second)
			l.sup.Batch(func() {
				if err := l.sup.Task(said(l.rig, refusal)); err != nil {
					t.Error(err)
				}
				for range maxUnseen {
					if err := l.sup.Wake(Wake{Origin: OriginWorker, Thread: "J1", Text: "still waiting"}); err != nil {
						t.Error(err)
					}
				}
			})
			l.quiet(t)
			l.say = say
		}},
		{"a note, then the failure", func(t *testing.T, l *lostRig) {
			say := l.say
			l.say = func(_ string, call callFunc) bool {
				call("brain", "note", map[string]any{"kind": "tell", "text": "Hm."})
				return true
			}
			l.eng.mu.Lock()
			l.eng.failAfter = true
			l.eng.mu.Unlock()
			l.answer(t, refusal)
			l.say = say
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLostRig(t, "p1", "p2")
			tc.lose(t, l)
			l.turns, l.got = nil, nil
			var env string
			say := l.say
			l.say = func(text string, call callFunc) bool {
				env = text
				return say != nil && say(text, call)
			}
			l.outside(t)
			l.refused(t)
			if strings.Contains(env, refusal) || !strings.Contains(env, `request="p1"`) || !strings.Contains(env, "was lost") {
				t.Errorf("envelope = %q", env)
			}

			// Asked once more, their next words count.
			l.say = func(_ string, call callFunc) bool {
				askAbout(call, "Once more: go ahead?", "p1", "p2")
				l.say = nil
				return true
			}
			l.outside(t)
			l.got = nil
			l.answer(t, "yes")
			if len(l.got) != 2 || l.got[0] != allowedOnce || l.got[1] != allowedOnce {
				t.Errorf("after asking again: %q", l.got)
			}
		})
	}
}

// TestLostWordsLeaveANewQuestionOpen: a turn that asks and then fails has its
// question still open when the words are given again.
func TestLostWordsLeaveANewQuestionOpen(t *testing.T) {
	for _, requests := range [][]string{{"p1"}, nil} {
		l := newLostRig(t, "p1")
		first := true
		l.say = func(_ string, call callFunc) bool {
			if first {
				first = false
				askAbout(call, "Sure?", requests...)
				l.eng.mu.Lock()
				l.eng.failAfter = true
				l.eng.mu.Unlock()
				return true
			}
			return false
		}
		l.answer(t, refusal)
		if q := l.session(t, "J1").Question; q == nil || q.Text != "Sure?" {
			t.Errorf("question = %+v, turns = %q", q, l.turns)
		}
	}
}

// TestNoAskAfterFinish: a question of a job that ends with the turn would
// have no one to take its answer.
func TestNoAskAfterFinish(t *testing.T) {
	r := newRig(t, Config{})
	var out string
	r.on("tell Tom", func(_ *testing.T, _ int, _ string, call callFunc) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Done."})
		call("brain", "finish", map[string]any{"summary": "done"})
		out = call("brain", "ask", map[string]any{"question": "Shall I tell Tom?"})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "tell Tom"})
	if !strings.HasPrefix(out, "ERROR") || r.session(t, "J1").Question != nil || len(r.Notes()) != 1 {
		t.Fatalf("ask = %q, session = %+v", out, r.session(t, "J1"))
	}
}

// TestDroppedQuestionIsUnanswered: a question dropped with its session may
// still be answered, so the next words allow nothing.
func TestDroppedQuestionIsUnanswered(t *testing.T) {
	r := newRig(t, Config{})
	r.sup.mu.Lock()
	defer r.sup.mu.Unlock()
	ss := r.sup.newSession("J1", "tell Tom", OriginFront, "")
	ss.question = &Question{Text: "Shall I tell Tom?", Shown: t0}
	r.sup.drop(ss)
	if !ss.givenUp.Equal(t0) {
		t.Fatalf("givenUp = %v", ss.givenUp)
	}
}
