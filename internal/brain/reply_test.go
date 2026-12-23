package brain

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestReplyToAnOlderQuestionAllowsNothing: a yes sent as a reply to a
// question that is closed does not answer the job's next one. A plain one
// after it still does, and so does a reply to the open question.
func TestReplyToAnOlderQuestionAllowsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		// reply is what the yes replies to: "older" the job's closed
		// question, "open" the open one, "" nothing, else that text.
		reply  string
		counts bool
	}{
		{"no reply", "", true},
		{"to the open question", "open", true},
		{"to an older question of the job", "older", false},
		{"to another job's question", "another-jobs-note", false},
		{"to anything else", "tg-7", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fw := newFakeWorkers()
			r := newRig(t, Config{Workers: fw})
			var allow, told string
			r.on("deploy the site", func(_ *testing.T, n int, text string, call callFunc) {
				switch n {
				case 1:
					call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
					askOperator(call, "Which host?", "high")
				case 2: // answered
				case 3: // p1 came
					askAbout(call, "It wants to delete the old site. Go ahead?", "p1")
				default:
					told = text
					allow = allowPerm(call, "p1")
				}
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
			r.clock.Advance(time.Second)
			r.answer(t, "the second one")
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			notes := r.Notes()
			var asked []string
			for _, n := range notes {
				if n.Kind == front.NoteAsk {
					asked = append(asked, n.ID)
				}
			}
			if len(asked) != 2 {
				t.Fatalf("asked %d questions: %+v", len(asked), notes)
			}
			reply := map[string]string{"older": asked[0], "open": asked[1]}[tc.reply]
			if reply == "" {
				reply = tc.reply
			}
			r.clock.Advance(time.Second)
			yes := said(r, "yes")
			yes.ReplyTo = reply
			r.task(t, yes)
			if tc.counts {
				if allow != allowedOnce || strings.Contains(told, elsewhereAttr) {
					t.Fatalf("allow = %q, told = %s", allow, told)
				}
				return
			}
			if !strings.Contains(allow, needsAnswer) || len(fw.decided) != 0 {
				t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
			}
			if !strings.Contains(told, elsewhereAttr) || r.session(t, "J1").State != StateWaiting {
				t.Fatalf("state = %s, told = %s", r.session(t, "J1").State, told)
			}
			// Plain words still answer it.
			r.clock.Advance(time.Second)
			r.answer(t, "yes")
			if allow != allowedOnce {
				t.Fatalf("a plain yes: %q", allow)
			}
		})
	}
}

// TestReplyLeavesAPlainQuestionOpen: a reply to something else does not
// close a question without a request, and does not count as a late answer's
// turn; a plain answer or a reply to it closes it.
func TestReplyLeavesAPlainQuestionOpen(t *testing.T) {
	for _, toIt := range []bool{false, true} {
		t.Run(map[bool]string{false: "then plain words", true: "then a reply to it"}[toIt], func(t *testing.T) {
			r := newRig(t, Config{})
			r.on("book a table", func(_ *testing.T, n int, _ string, call callFunc) {
				if n == 1 {
					askOperator(call, "Which day?", "normal")
				}
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "book a table"})
			r.clock.Advance(time.Second)
			other := said(r, "Friday")
			other.ReplyTo = "tg-7"
			r.task(t, other)
			if s := r.session(t, "J1"); s.State != StateWaiting {
				t.Fatalf("after a reply to something else: %s", s.State)
			}
			r.clock.Advance(time.Second)
			yes := said(r, "Friday")
			if toIt {
				yes.ReplyTo = r.Notes()[0].ID
			}
			r.task(t, yes)
			if s := r.session(t, "J1"); s.State == StateWaiting {
				t.Fatalf("after the answer: %s", s.State)
			}
		})
	}
}

// TestReplyInTheSameTurnIsStillMarked: a plain message closes the question
// before the turn reads a reply to something else that came behind it; the
// reply is still marked.
func TestReplyInTheSameTurnIsStillMarked(t *testing.T) {
	ss := &session{question: &Question{Note: "note-2", Shown: t0, Permissions: []string{"w-1/p1"}},
		perms: map[string]permission{"w-1/p1": {asked: true}}}
	asked := ss.question
	yes := Wake{Origin: OriginFront, Said: "yes", ReplyTo: "note-1", At: t0.Add(2 * time.Second)}
	ss.question = nil // the plain message before it
	ss.perms["w-1/p1"] = permission{asked: true, answered: true}
	if !ss.repliesElsewhere(yes, asked) {
		t.Error("not marked in the turn that had the question")
	}
	if !ss.repliesElsewhere(yes, nil) {
		t.Error("not marked while a yes stands")
	}
	ss.takeBack()
	if ss.repliesElsewhere(yes, nil) {
		t.Error("marked with nothing open and no yes")
	}
}

// TestReplyAfterAQuestionWasGivenUp: the first plain words after a question
// was given up allow nothing. A reply to something else is not those words,
// so it does not let the plain ones after it allow.
func TestReplyAfterAQuestionWasGivenUp(t *testing.T) {
	var allow []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		if strings.Contains(text, `<wake origin="front"`) {
			allow = append(allow, allowPerm(call, "p1"))
			if allow[len(allow)-1] != allowedOnce {
				askAbout(call, "It wants to deploy. Go ahead?", "p1") // refused while open
			}
			return
		}
		askAbout(call, "It wants to deploy. Go ahead?", "p1")
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.advance(t, 11*time.Minute) // given up, and asked once more
	r.clock.Advance(time.Second)
	old := said(r, "yes")
	old.ReplyTo = r.Notes()[1].ID // the first question, after "On it."
	r.task(t, old)
	r.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || !strings.Contains(allow[1], needsAnswer) || len(fw.decided) != 0 {
		t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
	}
	r.answer(t, "yes")
	if allow[len(allow)-1] != allowedOnce {
		t.Fatalf("asked once more: %q", allow)
	}
}

// TestReplyTakesAYesBack: where plain words would ask every request again, as
// a question was given up, a reply to something else does not leave an
// earlier yes standing either: it may be a no.
func TestReplyTakesAYesBack(t *testing.T) {
	ss := &session{givenUp: t0, perms: map[string]permission{"w-1/p1": {asked: true, answered: true}}}
	(&Supervisor{}).hear(ss, Wake{Origin: OriginFront, Said: "no", ReplyTo: "tg-7", At: t0.Add(time.Second)})
	if p := ss.perms["w-1/p1"]; p.answered || !p.late || !ss.givenUp.Equal(t0) {
		t.Fatalf("permission = %+v, given up %v", p, ss.givenUp)
	}
}

// TestReplyElsewhereTakesAYesBack: a "no" sent as a reply to the question
// that was just answered takes back a yes that still waits to be used, whether
// the session has asked something else since or a newer message kept it from
// deciding.
func TestReplyElsewhereTakesAYesBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		// other says the yes turn asks about something else; else the "no"
		// comes while that turn runs.
		other bool
	}{
		{"with another question open", true},
		{"while the yes turn runs", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				r           *rig
				turns       int
				allow, told string
				no          front.Task
				fw          *fakeWorkers
			)
			// A warm process: a yes ends with its process.
			r, fw = deployRig(t, Config{KeepWarm: true}, func(text string, call callFunc) {
				switch turns++; turns {
				case 1: // p1 came
					askAbout(call, "Delete the old site?", "p1")
					return
				case 2: // yes, before p1 is decided
					no = said(r, "no, stop")
					no.ReplyTo = r.Notes()[1].ID // the question, after "On it."
					no.At = no.At.Add(time.Millisecond)
					if tc.other {
						askOperator(call, "Tell Tom too?", "high")
					} else if err := r.sup.Task(no); err != nil {
						t.Error(err)
					}
					return
				case 3:
					told = text
				}
				allow = allowPerm(call, "p1")
				if strings.Contains(allow, needsAnswer) {
					askAbout(call, "Delete it after all?", "p1") // refused while one is open
				}
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.answer(t, "yes")
			if tc.other {
				r.clock.Advance(time.Second)
				no.At = r.clock.Now()
				r.task(t, no)
			}
			if !strings.Contains(allow, needsAnswer) || len(fw.decided) != 0 {
				t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
			}
			if !strings.Contains(allow, repliedSince) || !strings.Contains(told, elsewhereAttr) {
				t.Errorf("allow = %q, told = %s", allow, told)
			}
			// The job asked once more, or still waits for its other answer; a
			// plain yes after the next question allows.
			r.answer(t, "yes")
			if tc.other == (allow == allowedOnce) {
				t.Errorf("the next plain yes: %q", allow)
			}
		})
	}
}

const (
	elsewhereAttr = ` reply="elsewhere"`
	repliedSince  = "words that came after it may take it back"
	setAsideNote  = "<earlier>" + setAsideNotice + "</earlier>"
)
