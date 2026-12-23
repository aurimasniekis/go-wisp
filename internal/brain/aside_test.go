package brain

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

const newAsideNote = "<earlier>" + asideNotice + "</earlier>"

// TestWordsSetAsideWithTheClosingWords: words set aside in the turn that also
// closes the question are marked as no answer to it, and not as given before.
func TestWordsSetAsideWithTheClosingWords(t *testing.T) {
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
	early := said(r, "yes")
	early.ReplyTo = "tg-7"
	r.clock.Advance(time.Second)
	r.sup.Batch(func() {
		for _, tk := range []front.Task{early, said(r, "hm, what is in it?")} {
			if err := r.sup.Task(tk); err != nil {
				t.Fatal(err)
			}
		}
	})
	r.quiet(t)
	got := turns[len(turns)-1]
	if len(turns) != 2 || !strings.Contains(got, newAsideNote+"yes") || strings.Count(got, "<earlier>") != 1 {
		t.Fatalf("turns = %d: %s", len(turns), got)
	}
}

// TestWordsSetAsideInAFailedTurnWithTheClosingWords: the answer waits while
// the turn that had the words fails, so the rescue turn closes the question and
// says they were given before.
func TestWordsSetAsideInAFailedTurnWithTheClosingWords(t *testing.T) {
	var turns []string
	var r *rig
	var fw *fakeWorkers
	r, fw = deployRig(t, Config{}, func(text string, call callFunc) {
		turns = append(turns, text)
		switch len(turns) {
		case 1:
			askAbout(call, "Delete the old site?", "p1")
		case 2:
			r.clock.Advance(time.Second)
			if err := r.sup.Task(said(r, "ok")); err != nil {
				t.Error(err)
			}
			r.eng.mu.Lock()
			r.eng.failAfter = true
			r.eng.mu.Unlock()
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.clock.Advance(time.Second)
	no := said(r, "no, stop")
	no.ReplyTo = "tg-7"
	r.task(t, no)
	got := turns[len(turns)-1]
	if len(turns) != 3 || !strings.Contains(got, setAsideNote+"no, stop") || strings.Count(got, ">no, stop") != 1 {
		t.Fatalf("turns = %d: %s", len(turns), got)
	}
}

// TestExpiredQuestionGivesTheWordsSetAside: a "no" that reached no model is
// in the turn that tells of the expiry, before the session asks again.
func TestExpiredQuestionGivesTheWordsSetAside(t *testing.T) {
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
	no := said(r, "no, stop")
	no.ReplyTo = "tg-7"
	r.eng.mu.Lock()
	r.eng.startErrs = 3 // the turn, the advisor and the rescue
	r.eng.mu.Unlock()
	r.task(t, no)
	r.advance(t, 11*time.Minute)
	got := turns[len(turns)-1]
	if len(turns) != 2 || !strings.Contains(got, "No answer by") || !strings.Contains(got, setAsideNote+"no, stop") ||
		!strings.Contains(got, elsewhereAttr) {
		t.Fatalf("turns = %d: %s", len(turns), got)
	}
	r.answer(t, "thanks")
	if got := turns[len(turns)-1]; strings.Contains(got, "no, stop") {
		t.Errorf("given again after the expiry: %s", got)
	}
}

// TestWordsGivenWithAnExpiryAreNotHeardAgain: words written after the question
// was shown, and overtaken, go with the rescue when the expiry's turn fails.
// Heard as new there, they would pass for the answer to the expired question,
// and the next plain yes would count at once.
func TestWordsGivenWithAnExpiryAreNotHeardAgain(t *testing.T) {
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
		case strings.Contains(text, "No answer by"):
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
	r.advance(t, 11*time.Minute)
	if got := turns[len(turns)-1]; !strings.Contains(got, `origin="rescue"`) || !strings.Contains(got, ">no, stop") {
		t.Fatalf("no rescue with the words: %s", got)
	}
	r.answer(t, "ok")
	if !strings.Contains(allow, needsAnswer) || len(fw.decided) != 0 {
		t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
	}
}

// TestWordsSetAsideStayOutAfterARescueThatDoesNotStart: the turn that had the
// words fails and the rescue's start fails. They stay with the open question
// and are given with no other turn, which could have an order among them done
// again.
func TestWordsSetAsideStayOutAfterARescueThatDoesNotStart(t *testing.T) {
	var turns []string
	var r *rig
	var fw *fakeWorkers
	r, fw = deployRig(t, Config{}, func(text string, call callFunc) {
		turns = append(turns, text)
		switch len(turns) {
		case 1:
			askAbout(call, "Delete the old site?", "p1")
		case 2:
			r.eng.mu.Lock()
			r.eng.failAfter, r.eng.startErrs = true, 2 // the advisor and the rescue
			r.eng.mu.Unlock()
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.clock.Advance(time.Second)
	mail := said(r, "also mail Tom the link")
	mail.ReplyTo = "tg-7"
	r.task(t, mail)
	r.clock.Advance(time.Second)
	fw.ask("w-1", perm(r, "p2"))
	r.quiet(t)
	if got := turns[len(turns)-1]; len(turns) != 3 || strings.Contains(got, "also mail Tom") {
		t.Fatalf("turns = %d: %s", len(turns), got)
	}
	r.answer(t, "ok")
	if got := turns[len(turns)-1]; !strings.Contains(got, setAsideNote+"also mail Tom the link") {
		t.Fatalf("not given with the closing turn: %s", got)
	}
}
