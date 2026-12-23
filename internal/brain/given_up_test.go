package brain

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestExpiryDuringAFailingTurnDoesNotHearTheWordsAgain: the question expires
// while the turn that had the overtaken "no" runs, and that turn then fails.
// Heard as new in the rescue, the "no" would pass for the answer to the expired
// question, and the next plain yes would count at once.
func TestExpiryDuringAFailingTurnDoesNotHearTheWordsAgain(t *testing.T) {
	var turns []string
	var allow string
	var r *rig
	var fw *fakeWorkers
	r, fw = deployRig(t, Config{}, func(text string, call callFunc) {
		turns = append(turns, text)
		switch {
		case len(turns) == 1:
			askAbout(call, "Delete the old site?", "p1")
		case strings.Contains(text, `origin="rescue"`):
			askAbout(call, "Delete it after all?", "p1")
		case strings.Contains(text, ">no, stop<"):
			r.clock.Advance(11 * time.Minute)
			r.sup.Tick()
			r.eng.mu.Lock()
			r.eng.failAfter = true
			r.eng.mu.Unlock()
		case strings.Contains(text, ">ok<"):
			allow = allowPerm(call, "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.clock.Advance(time.Second)
	no := said(r, "no, stop")
	r.clock.Advance(time.Second)
	photo := said(r, "nice photo")
	photo.ReplyTo = "tg-7"
	r.task(t, photo)
	r.task(t, no)
	if got := turns[len(turns)-1]; !strings.Contains(got, `origin="rescue"`) || !strings.Contains(got, ">no, stop") {
		t.Fatalf("no rescue with the words: %s", got)
	}
	r.answer(t, "ok")
	if !strings.Contains(allow, needsAnswer) || len(fw.decided) != 0 {
		t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
	}
}

// restartedDeploy is the deploy job restored from st with a clock that starts at
// start: it starts its worker again, and answer, if any, brings the operator's
// words. An hour on
// the worker asks for p2, which the job tries to allow at each "ok", asking once
// more after the first try. It returns what the tries said.
func restartedDeploy(t *testing.T, st Store, start time.Time, answer func(*rig)) (*rig, *fakeWorkers, *[]string) {
	t.Helper()
	allow := &[]string{}
	fw := newFakeWorkers()
	eng := &fakeEngine{t: t, turns: map[string][]string{}, scripts: map[string]script{
		"deploy the site": func(_ *testing.T, _ int, text string, call callFunc) {
			switch {
			case strings.Contains(text, `origin="restart"`):
				call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
				call("brain", "note", map[string]any{"kind": "tell", "text": "Starting again."})
			case strings.Contains(text, `origin="worker"`):
				askAbout(call, "Run the deploy?", "p2")
			case strings.Contains(text, ">ok<"):
				*allow = append(*allow, allowPerm(call, "p2"))
				if len(*allow) == 1 {
					askAbout(call, "Run the deploy? (once more)", "p2")
				}
			}
		},
	}}
	r := newRigAt(t, Config{Store: st, Workers: fw}, eng, start)
	r.quiet(t)
	if answer != nil {
		answer(r)
	}
	r.advance(t, time.Hour) // past a retry and the spacing of the restored
	fw.ask("w-1", perm(r, "p2"))
	r.quiet(t)
	return r, fw, allow
}

// TestWordsFromBeforeARestartDoNotClearAGivenUpQuestion: wisp stops with the
// overtaken "no" not yet read by a turn that ended. Saved without a mark, it is
// heard as new after the restart, so it must not pass for the answer to the old
// question: the first yes to the next request is asked about once more.
func TestWordsFromBeforeARestartDoNotClearAGivenUpQuestion(t *testing.T) {
	for _, tc := range []struct {
		name string
		// expires says when the question expires: before the rescue of the
		// failed turn, in the turn that the stop cuts, or not at all.
		beforeRescue, inCutTurn bool
	}{
		{name: "expired, stopped before the rescue", beforeRescue: true},
		{name: "cut with the question open"},
		{name: "expired in the turn that is cut", inCutTurn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &memStore{m: map[string]SessionView{}}
			in, closed := make(chan struct{}), make(chan struct{})
			var turns int
			var r *rig
			var fw *fakeWorkers
			r, fw = deployRig(t, Config{Store: st}, func(text string, call callFunc) {
				turns++
				if turns == 1 {
					askAbout(call, "Delete the old site?", "p1")
					return
				}
				if !strings.Contains(text, ">no, stop<") {
					return
				}
				if tc.beforeRescue {
					var once sync.Once
					r.eng.mu.Lock()
					r.eng.failAfter = true
					// The advisor's start: the rescue has not begun.
					r.eng.onStart = func(int) {
						once.Do(func() {
							r.clock.Advance(11 * time.Minute)
							r.sup.Tick()
							go func() {
								defer close(closed)
								if err := r.sup.Close(); err != nil {
									t.Error(err)
								}
							}()
							<-r.sup.ctx.Done()
						})
					}
					r.eng.mu.Unlock()
					return
				}
				if tc.inCutTurn {
					r.clock.Advance(11 * time.Minute)
					r.sup.Tick()
				}
				r.eng.mu.Lock()
				r.eng.block = func(ctx context.Context, _ string) {
					close(in)
					<-ctx.Done()
				}
				r.eng.mu.Unlock()
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.clock.Advance(time.Second)
			no := said(r, "no, stop")
			r.clock.Advance(time.Second)
			photo := said(r, "nice photo")
			photo.ReplyTo = "tg-7"
			r.task(t, photo)
			if err := r.sup.Task(no); err != nil {
				t.Fatal(err)
			}
			if tc.beforeRescue {
				<-closed
			} else {
				<-in
				if err := r.sup.Close(); err != nil {
					t.Fatal(err)
				}
			}

			r2, fw2, allow := restartedDeploy(t, st, t0.Add(time.Minute), nil)
			r2.answer(t, "ok")
			if len(*allow) != 1 || !strings.Contains((*allow)[0], needsAnswer) || len(fw2.decided) != 0 {
				t.Fatalf("allow = %q, decided = %v", *allow, fw2.decided)
			}
			r2.answer(t, "ok")
			if len(*allow) != 2 || (*allow)[1] != allowedOnce {
				t.Fatalf("asked a third time: allow = %q, decided = %v", *allow, fw2.decided)
			}
		})
	}
}

// TestOpenQuestionAcrossARestart: the question is open when wisp stops. A plain
// answer written after the restart clears it, so the next request is asked
// about once. One written before wisp was back may have been overtaken, so the
// next request is asked about once more.
func TestOpenQuestionAcrossARestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before bool // the answer was written before wisp was back
		asks   int
	}{
		{name: "answered after the restart", asks: 1},
		{name: "answered before wisp was back", before: true, asks: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &memStore{m: map[string]SessionView{}}
			turns := 0
			r, fw := deployRig(t, Config{Store: st}, func(_ string, call callFunc) {
				turns++
				if turns == 1 {
					askAbout(call, "Delete the old site?", "p1")
				}
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.clock.Advance(time.Second)
			early := said(r, "no, stop")
			if err := r.sup.Close(); err != nil {
				t.Fatal(err)
			}

			r2, fw2, allow := restartedDeploy(t, st, t0.Add(time.Minute), func(r2 *rig) {
				if tc.before {
					r2.task(t, early)
				} else {
					r2.answer(t, "no, stop")
				}
			})
			for range tc.asks {
				r2.answer(t, "ok")
			}
			if len(*allow) != tc.asks || (*allow)[tc.asks-1] != allowedOnce {
				t.Fatalf("allow = %q, decided = %v", *allow, fw2.decided)
			}
		})
	}
}

// TestClockSetBackAfterARestart: wisp starts with a question open and a clock two
// hours ahead, which is then set right. The restart's time must not stay in the
// future once a question is shown, or no plain answer would be later than it.
func TestClockSetBackAfterARestart(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	turns := 0
	r, fw := deployRig(t, Config{Store: st}, func(_ string, call callFunc) {
		turns++
		if turns == 1 {
			askAbout(call, "Delete the old site?", "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}

	r2, fw2, allow := restartedDeploy(t, st, t0.Add(2*time.Hour), func(r2 *rig) {
		r2.clock.Set(t0.Add(time.Minute))
	})
	r2.answer(t, "ok")
	r2.answer(t, "ok")
	if len(*allow) != 2 || (*allow)[1] != allowedOnce {
		t.Fatalf("allow = %q, decided = %v", *allow, fw2.decided)
	}
}

// TestClockSetBackBeforeARestart: a question was given up, and a "no" with the
// time of its showing is saved unheard. wisp starts with a clock 30 seconds
// before that time. The restart must not move the given-up time back, or the
// "no" would clear it and the first yes to the next request would count.
func TestClockSetBackBeforeARestart(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	in := make(chan struct{})
	var turns int
	var r *rig
	var fw *fakeWorkers
	r, fw = deployRig(t, Config{Store: st}, func(text string, call callFunc) {
		turns++
		if turns == 1 {
			askAbout(call, "Delete the old site?", "p1")
			return
		}
		if strings.Contains(text, ">no, stop<") {
			r.eng.mu.Lock()
			r.eng.block = func(ctx context.Context, _ string) {
				close(in)
				<-ctx.Done()
			}
			r.eng.mu.Unlock()
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	no := said(r, "no, stop") // the clock still stands at the showing
	r.advance(t, 11*time.Minute)
	if err := r.sup.Task(no); err != nil {
		t.Fatal(err)
	}
	<-in
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}

	r2, fw2, allow := restartedDeploy(t, st, no.At.Add(-30*time.Second), nil)
	r2.answer(t, "ok")
	r2.answer(t, "ok")
	if len(*allow) != 2 || !strings.Contains((*allow)[0], needsAnswer) || (*allow)[1] != allowedOnce {
		t.Fatalf("allow = %q, decided = %v", *allow, fw2.decided)
	}
}
