package brain

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestReplyHeardAgain: the job can hear the reply that answered its question
// twice, after a failed start or as two tasks of one message. It does not take
// its own yes back then. Another message does, also one of equal words written
// in the same second.
func TestReplyHeardAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		// startFails fails the process the yes should start; tasks is how many
		// the Front makes of the yes.
		startFails bool
		tasks      int
		// next are the words of another reply to the same question, sent
		// before the job decides; empty for none.
		next string
	}{
		{"after a failed start", true, 1, ""},
		{"as two tasks of one message", false, 2, ""},
		{"a no after it", false, 1, "no, stop"},
		{"a no after a failed start", true, 1, "no, stop"},
		{"a no after two tasks", false, 2, "no, stop"},
		{"the same words again after it", false, 1, "yes"},
		{"the same words again after two tasks", false, 2, "yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				r           *rig
				allow, told []string
				next        *front.Task
			)
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				if !strings.Contains(text, `<wake origin="front"`) {
					if len(allow) == 0 && !strings.Contains(text, `<wake origin="rescue"`) {
						askAbout(call, "Delete the old site?", "p1")
					}
					return
				}
				told = append(told, text)
				if next != nil {
					if err := r.sup.Task(*next); err != nil {
						t.Error(err)
					}
					next = nil
				}
				allow = append(allow, allowPerm(call, "p1"))
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.clock.Advance(time.Second)
			yes := said(r, "yes")
			yes.Re, yes.ReplyTo = "tg-100", r.Notes()[1].ID // the question, after "On it."
			if tc.next != "" {
				other := yes
				other.Re, other.Text, other.Said = "tg-101", tc.next, tc.next
				next = &other
			}
			if tc.startFails {
				r.eng.startErrs = 1
			}
			r.sup.Batch(func() {
				for i := range tc.tasks {
					tk := yes
					if i > 0 {
						tk.Text = "Also tell Tom."
					}
					if err := r.sup.Task(tk); err != nil {
						t.Fatal(err)
					}
				}
			})
			r.quiet(t)
			if len(allow) == 0 {
				t.Fatal("never decided")
			}
			if tc.next == "" {
				if allow[0] != allowedOnce || len(fw.decided) != 1 || strings.Contains(told[0], elsewhereAttr) {
					t.Fatalf("allow = %q, decided = %v, told = %s", allow, fw.decided, told[0])
				}
				return
			}
			last := allow[len(allow)-1]
			if len(fw.decided) != 0 || !strings.Contains(last, needsAnswer) || !strings.Contains(last, repliedSince) {
				t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
			}
			// Only the message that takes it back is marked.
			if got := told[len(told)-1]; strings.Count(got, elsewhereAttr) != 1 {
				t.Fatalf("told = %s", got)
			}
		})
	}
}

// TestYesHeardAgainAfterANo: the Front makes two tasks of one yes, with the
// operator's "no" handed over between them. The session reads the yes last, so
// it no longer counts.
func TestYesHeardAgainAfterANo(t *testing.T) {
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
			yes.Re = "tg-100"
			if toIt {
				yes.ReplyTo = r.Notes()[1].ID // the question, after "On it."
			}
			r.clock.Advance(time.Second)
			no := said(r, "no, stop")
			no.Re = "tg-101"
			r.sup.Batch(func() {
				for _, tk := range []front.Task{yes, no, yes} {
					r.give(t, tk)
				}
			})
			r.quiet(t)
			if len(fw.decided) != 0 || len(allow) != 1 || !strings.Contains(allow[0], needsAnswer) || !strings.Contains(allow[0], repliedSince) {
				t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
			}
		})
	}
}

// TestTwoTasksOfAYesAcrossAQuestion: the Front makes two tasks of one yes. The
// first is read in the turn that allows the request, and that turn asks another
// question. The second task is read in the turn after, while the new question is
// open. It replies to the question the yes answered, so it is marked and answers
// nothing, and the new question stays open.
func TestTwoTasksOfAYesAcrossAQuestion(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	var allow, read string
	var other front.Task
	r.on("deploy the site", func(_ *testing.T, n int, text string, call callFunc) {
		switch {
		case n == 1:
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
			call("brain", "note", map[string]any{"kind": "tell", "text": "On it."})
		case !strings.Contains(text, `<wake origin="front"`):
			askAbout(call, "Delete the old site?", "p1")
		case allow == "":
			allow = allowPerm(call, "p1")
			askOperator(call, "Drop the database?", "high")
			if err := r.sup.Task(other); err != nil {
				t.Error(err)
			}
		default:
			read = text
		}
	})
	start := said(r, "deploy the site")
	start.New = true
	r.task(t, start)
	r.clock.Advance(time.Second)
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.clock.Advance(time.Second)
	yes := said(r, "yes")
	yes.Re, yes.ReplyTo = "tg-100", r.Notes()[1].ID // the question, after "On it."
	other = yes
	other.Text = "Also tell Tom."
	r.task(t, yes)
	if allow != allowedOnce {
		t.Fatalf("the yes allowed %q", allow)
	}
	if read == "" {
		t.Fatal("the second task was never read")
	}
	if !strings.Contains(read, elsewhereAttr) {
		t.Fatalf("the second task is not marked, so it reads as an answer: %s", read)
	}
	if s := r.session(t, "J1"); s.State != StateWaiting {
		t.Fatalf("state = %s", s.State)
	}
}
