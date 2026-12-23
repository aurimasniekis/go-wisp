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
