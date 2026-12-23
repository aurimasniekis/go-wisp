package brain

import (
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
