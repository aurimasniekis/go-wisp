package brain

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

type callFunc = func(server, tool string, args map[string]any) string

func allowPerm(call callFunc, permission string) string {
	return call("brain", "decide_permission", map[string]any{"worker": "w-1", "permission": permission, "allow": true})
}

func askOperator(call callFunc, question, urgency string) string {
	return call("brain", "ask", map[string]any{"question": question, "urgency": urgency})
}

func perm(r *rig, id string) worker.Permission {
	return worker.Permission{ID: id, Tool: "Bash", Summary: "Bash: make deploy", Asked: r.clock.Now()}
}

// TestPermissionWaitsForTheOpenQuestion: a request that comes while the
// session waits for an answer to something else waits its turn: its time
// stands still, the answer does not allow it, and the session is told to ask
// about it once the question is closed.
func TestPermissionWaitsForTheOpenQuestion(t *testing.T) {
	for _, givenUp := range []bool{false, true} {
		t.Run(map[bool]string{false: "answered", true: "given up"}[givenUp], func(t *testing.T) {
			fw := newFakeWorkers()
			r := newRig(t, Config{Workers: fw})
			var meanwhile, closed, early, allow string
			r.on("deploy the site", func(_ *testing.T, n int, text string, call callFunc) {
				switch n {
				case 1:
					call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
					askOperator(call, "Which host?", "high")
				case 2:
					meanwhile = text
					askOperator(call, "May it deploy?", "high") // refused
				case 3:
					closed = text
					early = allowPerm(call, "p1")
					askAbout(call, "It wants to deploy. Go ahead?", "p1")
				default:
					if allow = allowPerm(call, "p1"); allow != allowedOnce {
						askAbout(call, "It wants to deploy. Go ahead?", "p1")
						return
					}
					call("brain", "note", map[string]any{"kind": "tell", "text": "Deploying."})
				}
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			if !strings.Contains(meanwhile, `<permission worker="w-1" request="p1" waits="true">`) {
				t.Errorf("with a question open: %s", meanwhile)
			}
			if !fw.busy("w-1", "p1") {
				t.Fatal("the time runs though the operator can't be asked")
			}
			r.clock.Advance(time.Second)
			if givenUp {
				r.advance(t, 11*time.Minute)
			} else {
				r.task(t, said(r, "the second one"))
			}
			if !strings.Contains(closed, `<permission worker="w-1" request="p1">`) {
				t.Errorf("with the question closed: %s", closed)
			}
			if !strings.Contains(early, "needs the operator's answer") || len(fw.decided) != 0 {
				t.Fatalf("after an answer to another question: %q, decided = %v", early, fw.decided)
			}
			if fw.busy("w-1", "p1") {
				t.Fatal("asked, but the time stands still")
			}
			r.answer(t, "yes")
			if givenUp { // the first words after it may answer that one
				if !strings.Contains(allow, needsAnswer) || len(fw.decided) != 0 {
					t.Fatalf("the first words: %q, decided = %v", allow, fw.decided)
				}
				r.answer(t, "yes")
			}
			if allow != "Allowed once." {
				t.Fatalf("allow = %q", allow)
			}
		})
	}
}

// TestAllowNeedsAnAnswerAfterTheQuestion: words that came before the session
// asked about a request allow nothing, though it has asked.
func TestAllowNeedsAnAnswerAfterTheQuestion(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	var first, second string
	r.on("deploy the site", func(_ *testing.T, n int, _ string, call callFunc) {
		switch n {
		case 1:
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		case 2:
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		case 3:
			first = allowPerm(call, "p1")
		case 4:
			askAbout(call, "It wants to delete the old one. Go ahead?", "p2")
			second = allowPerm(call, "p2")
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes")
	r.clock.Advance(time.Second)
	fw.ask("w-1", perm(r, "p2"))
	r.quiet(t)
	if first != "Allowed once." {
		t.Fatalf("first = %q", first)
	}
	if !strings.Contains(second, "needs the operator's answer") || len(fw.decided) != 1 {
		t.Fatalf("second = %q, decided = %v", second, fw.decided)
	}
}

// TestStatusTellsOfARequest: a session that learns of a request from
// worker_status, before its wake, may ask about it and be answered.
func TestStatusTellsOfARequest(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	var allow string
	r.on("deploy the site", func(t *testing.T, n int, _ string, call callFunc) {
		if n > 1 {
			allow = allowPerm(call, "p1")
			return
		}
		call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		fw.mu.Lock()
		fw.ws["w-1"].Pending = []worker.Permission{{ID: "p1", Tool: "Bash"}}
		fw.mu.Unlock()
		if out := call("brain", "worker_status", map[string]any{"worker": "w-1"}); !strings.Contains(out, "p1") {
			t.Errorf("status = %s", out)
		}
		askAbout(call, "It wants to deploy. Go ahead?", "p1")
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
	r.answer(t, "yes")
	if allow != "Allowed once." {
		t.Fatalf("allow = %q", allow)
	}
}

// TestPermissionBusyUnseen: a request whose wake waits for a retry of a
// failed start does not run out.
func TestPermissionBusyUnseen(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	r.on("deploy the site", func(_ *testing.T, _ int, _ string, call callFunc) {
		call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
	if fw.busy("w-1", "p1") {
		t.Fatal("busy while idle")
	}
	r.eng.mu.Lock()
	r.eng.startErrs = -1
	r.eng.mu.Unlock()
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	if !fw.busy("w-1", "p1") {
		t.Fatalf("not busy: %+v", r.session(t, "J1"))
	}
}

// TestPermissionDeniedByWisp: a request wisp denied itself wakes the session
// with the reason; one the session or a person decided does not.
func TestPermissionDeniedByWisp(t *testing.T) {
	for _, tc := range []struct {
		name string
		why  string
		cut  bool
		by   string   // who has taken the terminal over
		want []string // in the wake; no wake when empty
	}{
		{"decided", "", false, "", nil},
		{"time ran out", "nobody answered in time", false, "", []string{"p1", "denied", "nobody answered in time"}},
		{"hook cut", "the permission hook was cut", true, "", []string{"p1", "the permission hook was cut", "dialog", "worker_stop"}},
		// The person there sees the dialog; the handback wakes the session.
		{"cut while taken over", "the permission hook was cut", true, "alice", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fw := newFakeWorkers()
			r := newRig(t, Config{Workers: fw})
			var wake string
			r.on("deploy the site", func(_ *testing.T, n int, text string, call callFunc) {
				switch n {
				case 1:
					call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
				case 3:
					wake = text
				}
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
			p := perm(r, "p1")
			fw.ask("w-1", p)
			r.quiet(t)
			in, _ := fw.Get("w-1")
			in.Pending, in.TakenBy = nil, tc.by
			fw.fn(worker.Event{Kind: worker.EventDecided, Worker: in, Permission: &p, Why: tc.why, Cut: tc.cut})
			r.quiet(t)
			if tc.want == nil && wake != "" {
				t.Errorf("woken: %s", wake)
			}
			for _, w := range tc.want {
				if !strings.Contains(wake, w) {
					t.Errorf("the wake lacks %q: %s", w, wake)
				}
			}
		})
	}
}
