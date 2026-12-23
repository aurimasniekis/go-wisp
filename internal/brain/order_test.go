package brain

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestYesFromBeforeAReplyAllowsNothing: the operator writes "yes", then "no"
// as a reply to another message, and the "no" reaches the job first. The yes
// that comes late allows nothing; a yes written after the "no" does.
func TestYesFromBeforeAReplyAllowsNothing(t *testing.T) {
	for _, toIt := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain yes", true: "yes as a reply to the question"}[toIt], func(t *testing.T) {
			var allow []string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				if strings.Contains(text, "request p1") {
					askAbout(call, "Delete the old site?", "p1")
					return
				}
				allow = append(allow, allowPerm(call, "p1"))
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.clock.Advance(time.Second)
			yes := said(r, "yes")
			if toIt {
				yes.ReplyTo = r.Notes()[1].ID // the question, after "On it."
			}
			r.clock.Advance(time.Second)
			no := said(r, "no, stop")
			no.ReplyTo = "tg-7"
			r.task(t, no)
			r.task(t, yes)
			if len(allow) != 2 || !strings.Contains(allow[1], needsAnswer) || len(fw.decided) != 0 {
				t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
			}
			// The session hears why, so that it can tell them.
			if !strings.Contains(allow[1], "before their latest reply") {
				t.Fatalf("not explained: %q", allow[1])
			}
			r.answer(t, "yes")
			if allow[len(allow)-1] != allowedOnce {
				t.Fatalf("a yes written after the no: %q", allow)
			}
		})
	}
}

// TestReplyToTheOpenQuestionKeepsTheGivenUpMark: a question was given up, and
// the operator replies "yes" to the next one. The reply says what it answers,
// so it counts at once, and their next plain words may still answer the one
// that was given up.
func TestReplyToTheOpenQuestionKeepsTheGivenUpMark(t *testing.T) {
	var allow []string
	var fwPerm func()
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		switch {
		case strings.Contains(text, ">ask<"):
			askOperator(call, "Delete the backup?", "high")
		case strings.Contains(text, "request p1"):
			askAbout(call, "Delete the old site?", "p1")
		case strings.Contains(text, ">yes, the site<"):
			allow = append(allow, allowPerm(call, "p1"))
			fwPerm()
			askAbout(call, "Drop the database?", "p2")
		case strings.Contains(text, ">yes<"):
			allow = append(allow, allowPerm(call, "p2"))
			if allow[len(allow)-1] != allowedOnce {
				askAbout(call, "Drop the database?", "p2")
			}
		}
	})
	fwPerm = func() { fw.ask("w-1", perm(r, "p2")) }
	r.answer(t, "ask")
	r.advance(t, 11*time.Minute) // given up
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	notes := r.Notes()
	r.clock.Advance(time.Second)
	yes := said(r, "yes, the site")
	yes.ReplyTo = notes[len(notes)-1].ID
	r.task(t, yes)
	if len(allow) != 1 || allow[0] != allowedOnce {
		t.Fatalf("the reply to the open question: %q", allow)
	}
	r.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[1], needsAnswer) {
		t.Fatalf("a plain yes, which may answer the given-up question: %q", allow)
	}
	r.answer(t, "yes")
	if allow[len(allow)-1] != allowedOnce {
		t.Fatalf("asked once more: %q", allow)
	}
}

// TestWordsSetAsideStay: words that leave the question about a request open
// may be a "no", and the turns that should give them to the session can fail.
// The session has them next to the yes that comes later, and no longer than the
// question is open.
func TestWordsSetAsideStay(t *testing.T) {
	for _, tc := range []struct {
		name       string
		overtaken  bool // plain, and a reply to something else came first
		startFails int
	}{
		{"overtaken, and no process starts", true, 2},
		{"overtaken, and the process that read them ends", true, 0},
		{"overtaken, and the next start fails too", true, 3},
		{"a reply to something else, and no process starts", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var turns []string
			var allow string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				turns = append(turns, text)
				switch {
				case strings.Contains(text, "request p1"):
					askAbout(call, "Delete the old site?", "p1")
				case strings.Contains(text, ">ok<"):
					allow = allowPerm(call, "p1")
				}
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.clock.Advance(time.Second)
			no := said(r, "no, stop")
			if tc.overtaken {
				r.clock.Advance(time.Second)
				photo := said(r, "nice photo")
				photo.ReplyTo = "tg-7"
				r.task(t, photo)
			} else {
				no.ReplyTo = "tg-7"
			}
			r.eng.mu.Lock()
			r.eng.startErrs = tc.startFails
			r.eng.mu.Unlock()
			r.task(t, no)
			r.answer(t, "ok")
			got := turns[len(turns)-1]
			if i := strings.Index(got, ">no, stop"); i < 0 || i > strings.Index(got, ">ok<") || strings.Count(got, ">no, stop") != 1 {
				t.Fatalf("the turn of the yes lacks the no before it: %s", got)
			}
			if !tc.overtaken && !strings.Contains(got, elsewhereAttr) {
				t.Errorf("not marked as a reply to something else: %s", got)
			}
			if allow != allowedOnce {
				t.Errorf("allow = %q", allow)
			}
			r.answer(t, "thanks")
			if got := turns[len(turns)-1]; strings.Contains(got, "no, stop") {
				t.Errorf("given again after the question was closed: %s", got)
			}
		})
	}
}

// TestWordsSetAsideAreNotRepeated: an order the operator sends as a reply to
// another message while a question is open is not given with every turn, which
// could have it done again: only once more, with the turn that closes the
// question, and marked as not to be done twice.
func TestWordsSetAsideAreNotRepeated(t *testing.T) {
	var turns []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		turns = append(turns, text)
		if len(turns) == 1 {
			askAbout(call, "Delete the old site?", "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.clock.Advance(time.Second)
	mail := said(r, "also mail Tom the link")
	mail.ReplyTo = "tg-7"
	r.task(t, mail)
	for _, p := range []string{"p2", "p3", "p4"} {
		r.clock.Advance(time.Second)
		fw.ask("w-1", perm(r, p))
		r.quiet(t)
	}
	r.answer(t, "hm, what is in it?")
	var had []int
	for i, text := range turns {
		if strings.Contains(text, "also mail Tom the link") {
			had = append(had, i)
		}
	}
	if len(turns) != 6 || !slices.Equal(had, []int{1, 5}) {
		t.Fatalf("given in turns %v of %d", had, len(turns))
	}
	if strings.Contains(turns[1], setAsideNote) || !strings.Contains(turns[5], setAsideNote+"also mail Tom the link") {
		t.Fatalf("not explained where it is given again: %s", turns[5])
	}
	if strings.Contains(turns[5], setAsideNote+"hm, what") {
		t.Fatalf("the words that close it are marked too: %s", turns[5])
	}
}

// TestWordsOutOfOrderTakeTheAnswerBack: what the operator wrote first comes
// after their answer, so the session would take it for their last word. They
// are asked once more. Words that come in order, and a second task made of the
// answer, change nothing.
func TestWordsOutOfOrderTakeTheAnswerBack(t *testing.T) {
	type msg struct {
		text string
		at   time.Duration // after the question was shown
		re   string
	}
	for _, tc := range []struct {
		name   string
		msgs   []msg // as they arrive, in one turn
		reply  bool  // the first is a reply to the question
		counts bool
	}{
		{"in order", []msg{{"yes", time.Second, "1"}, {"and tell Tom", 2 * time.Second, "2"}}, false, true},
		{"two tasks of the answer", []msg{{"yes", time.Second, "1"}, {"yes", time.Second, "1"}}, false, true},
		{"a yes from before the no", []msg{{"no, stop", 3 * time.Second, "2"}, {"yes", time.Second, "1"}}, false, false},
		{"a yes from before the no, a reply", []msg{{"no, stop", 3 * time.Second, "2"}, {"yes", time.Second, "1"}}, true, false},
		{"a yes from before the question", []msg{{"no, stop", 3 * time.Second, "2"}, {"yes", -time.Second, "1"}}, false, false},
		{"a yes from before the no after the answer", []msg{{"hm, ok", time.Second, "1"}, {"no, stop", 5 * time.Second, "3"}, {"yes", 3 * time.Second, "2"}}, false, false},
		{"within one second", []msg{{"no, stop", 3 * time.Second, "2"}, {"yes", 3*time.Second + 500*time.Millisecond, "1"}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var allow []string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				if strings.Contains(text, "request p1") {
					askAbout(call, "Delete the old site?", "p1")
					return
				}
				allow = append(allow, allowPerm(call, "p1"))
				if allow[len(allow)-1] != allowedOnce {
					askAbout(call, "Delete it after all?", "p1")
				}
			})
			r.clock.Advance(10 * time.Second)
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			shown := r.clock.Now()
			r.clock.Advance(10 * time.Second)
			r.sup.Batch(func() {
				for i, m := range tc.msgs {
					tk := said(r, m.text)
					tk.Re, tk.At = "tg-"+m.re, shown.Add(m.at)
					if tc.reply && i == 0 {
						tk.ReplyTo = r.Notes()[1].ID // the question, after "On it."
					}
					if err := r.sup.Task(tk); err != nil {
						t.Fatal(err)
					}
				}
			})
			r.quiet(t)
			if tc.counts {
				if len(allow) != 1 || allow[0] != allowedOnce {
					t.Fatalf("allow = %q", allow)
				}
				return
			}
			if len(allow) != 1 || !strings.Contains(allow[0], needsAnswer) || !strings.Contains(allow[0], repliedSince) {
				t.Fatalf("allow = %q", allow)
			}
			r.answer(t, "yes")
			if allow[len(allow)-1] != allowedOnce {
				t.Fatalf("asked once more: %q", allow)
			}
		})
	}
}

// TestWordsInOneSecond: a time from Telegram is in whole seconds, one from the
// web chat is not. Within one second nobody can tell which was first, so the
// words don't answer the question.
func TestWordsInOneSecond(t *testing.T) {
	for _, tc := range []struct {
		name string
		// no is when the reply to something else says it was written, yes when
		// the yes was: after the question was shown.
		no, yes time.Duration
	}{
		{"as a reply that came first", 12 * time.Second, 12*time.Second + 300*time.Millisecond},
		{"as the question", 0, 900 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var allow []string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				if strings.Contains(text, "request p1") {
					askAbout(call, "Delete the old site?", "p1")
					return
				}
				allow = append(allow, allowPerm(call, "p1"))
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			shown := r.clock.Now()
			r.clock.Advance(20 * time.Second)
			if tc.no > 0 {
				no := said(r, "no, stop")
				no.At, no.ReplyTo = shown.Add(tc.no), "tg-7"
				r.task(t, no)
			}
			yes := said(r, "yes")
			yes.At = shown.Add(tc.yes)
			r.task(t, yes)
			if !strings.Contains(allow[len(allow)-1], needsAnswer) || len(fw.decided) != 0 {
				t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
			}
			r.answer(t, "yes")
			if allow[len(allow)-1] != allowedOnce {
				t.Fatalf("a yes after both: %q", allow)
			}
		})
	}
}
