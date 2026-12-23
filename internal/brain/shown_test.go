package brain

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestShownLate: a question that reached the operator later than the brain was
// told is allowed by no yes written before that.
func TestShownLate(t *testing.T) {
	var got []string
	r, fw := deployRig(t, Config{}, func(_ string, call callFunc) {
		if out := allowPerm(call, "p1"); out != allowedOnce {
			got = append(got, out)
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	notes := r.Notes()
	q := notes[len(notes)-1]
	if q.Kind != front.NoteAsk {
		t.Fatalf("the last note is %+v", q)
	}
	r.sup.Shown(q.ID)
	r.clock.Advance(time.Second)
	early := said(r, "yes")
	r.clock.Advance(time.Second)
	r.sup.Shown(q.ID) // it has a time already
	r.sup.ShownLate("web_chat", "another note")
	if s := r.session(t, early.Thread); s.Question == nil || !s.Question.Shown.Before(early.At) {
		t.Fatalf("question %+v", s.Question)
	}
	r.sup.ShownLate("web_chat", q.ID)
	r.task(t, early)
	if len(fw.decided) != 0 || len(got) < 2 {
		t.Fatalf("a yes from before the question was shown: decided %q, told %q", fw.decided, got)
	}
	notes = r.Notes()
	r.sup.Shown(notes[len(notes)-1].ID)
	r.answer(t, "yes")
	if len(fw.decided) != 1 || !strings.Contains(fw.decided[0], "allow=true") {
		t.Errorf("a yes after it: decided %q, told %q", fw.decided, got)
	}
}

// TestReplyElsewhereLeavesAPlainQuestion: a reply that names something else
// answers no question, and leaves it open.
func TestReplyElsewhereLeavesAPlainQuestion(t *testing.T) {
	r := newRig(t, Config{})
	r.on("buy milk", func(_ *testing.T, n int, _ string, call callFunc) {
		if n == 1 {
			askOperator(call, "Which shop?", "normal")
		}
	})
	task := said(r, "buy milk")
	task.New = true
	r.task(t, task)
	other := said(r, "thanks")
	other.At, other.ReplyTo = r.clock.Now().Add(time.Second), "app-row-3"
	r.clock.Advance(time.Second)
	r.task(t, other)
	if s := r.session(t, task.Thread); s.Question == nil {
		t.Fatal("a reply to something else closed the question")
	}
	r.answer(t, "the near one")
	if s := r.session(t, task.Thread); s.Question != nil {
		t.Errorf("the answer left it open: %+v", s.Question)
	}
}
