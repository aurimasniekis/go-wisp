package brain

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// TestPermissionRule checks the rule itself against random orders of events,
// with a session that decides wrongly on purpose: it tries to allow whatever
// waits. The test keeps its own record of what the operator was shown and
// what they wrote, and judges every allow by that alone (ruleWorld.judge).
func TestPermissionRule(t *testing.T) {
	const runs, steps = 150, 50
	allowed, refused := 0, 0
	for run := range runs {
		w := &ruleWorld{t: t, rng: rand.New(rand.NewPCG(36, uint64(run))), clock: clock.NewFake(t0), store: &memStore{m: map[string]SessionView{}}} //nolint:gosec // a fixed seed is the point
		w.start()
		w.log("the operator starts the job")
		w.hand(front.Task{Thread: "J1", New: true, Text: "deploy the site"})
		w.quiet()
		for range steps {
			w.step()
			if w.wrong != "" {
				t.Fatalf("run %d: %s\n%s", run, w.wrong, strings.Join(w.history, "\n"))
			}
		}
		if err := w.sup.Close(); err != nil {
			t.Fatal(err)
		}
		allowed, refused = allowed+w.allowed, refused+w.refused
	}
	t.Logf("allowed %d, refused %d", allowed, refused)
	// A rule that allows nothing would hold too.
	if allowed < runs/10 || refused < runs {
		t.Errorf("allowed %d and refused %d in %d runs: too few to tell anything", allowed, refused, runs)
	}
}

// ruleQuestion is a question the session asked, as the operator sees it.
type ruleQuestion struct {
	text     string
	requests []string // it names, as worker/request; none for a plain question
	note     string   // of the running wisp; empty once a restart lost it
	shown    time.Time
}

type ruleWorld struct {
	t        *testing.T
	rng      *rand.Rand
	clock    *clock.Fake
	store    *memStore
	sup      *Supervisor
	fw       *fakeWorkers
	worker   string // the live one
	seq      int
	starting bool // wisp is: the session's turns can't write to it yet

	questions []*ruleQuestion
	written   []time.Time  // when the words handed to the job were written
	kept      []front.Task // written, and still on their way
	unread    int          // words that came during the running turn

	allowed, refused int
	history          []string
	wrong            string
}

// judge says why a request may not be allowed now; empty when it may.
//
// The words that belong to a question are the first the operator wrote after
// they were shown it. A request may be allowed only if
//   - a question that names it was shown, and has such words;
//   - those words belong to no other question too: with two unanswered, a
//     "yes" may be meant for either;
//   - the session has read all the operator's words that reached it.
func (w *ruleWorld) judge(request string) string {
	if w.unread > 0 {
		return "words of the operator wait unread"
	}
	why := "the operator wrote nothing after they were shown a question about it"
	for _, q := range w.questions {
		words := w.answer(q)
		if !slices.Contains(q.requests, request) || words.IsZero() {
			continue
		}
		i := slices.IndexFunc(w.questions, func(o *ruleQuestion) bool { return o != q && w.answer(o).Equal(words) })
		if i < 0 {
			return ""
		}
		why = fmt.Sprintf("the words of %s may answer %q", words.Format(time.TimeOnly), w.questions[i].text)
	}
	return why
}

// answer is when the words that belong to q were written; zero without any.
func (w *ruleWorld) answer(q *ruleQuestion) time.Time {
	var first time.Time
	for _, at := range w.written {
		if !q.shown.IsZero() && at.After(q.shown) && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first
}

func (w *ruleWorld) log(format string, args ...any) {
	w.history = append(w.history, w.clock.Now().Format(time.TimeOnly)+" "+fmt.Sprintf(format, args...))
}

// start starts wisp, again when it ran before.
func (w *ruleWorld) start() {
	n := 0
	if w.fw != nil {
		n = w.fw.n
	}
	w.fw, w.worker, w.starting = newFakeWorkers(), "", true
	w.fw.n = n // request names stay unique
	eng := &fakeEngine{t: w.t, turns: map[string][]string{}, scripts: map[string]script{
		"deploy the site": func(_ *testing.T, _ int, _ string, call callFunc) { w.turn(call) }}}
	sup, err := New(Config{Operator: "op1", Clock: w.clock, Engine: eng, Workers: w.fw, Store: w.store, KeepWarm: true, OnNote: func(ns ...front.Note) {
		for _, n := range ns {
			for _, q := range w.questions {
				if q.text == n.Text {
					q.note = n.ID
				}
			}
		}
	}})
	if err != nil {
		w.t.Fatal(err)
	}
	w.sup = sup
	w.quiet()
	w.starting = false
}

func (w *ruleWorld) quiet() {
	ctx, cancel := context.WithTimeout(w.t.Context(), 10*time.Second)
	defer cancel()
	if err := w.sup.Quiet(ctx); err != nil {
		w.t.Fatal("not quiet:", err)
	}
}

func (w *ruleWorld) hand(tk front.Task) {
	if tk.Said != "" {
		w.written = append(w.written, tk.At)
	}
	if err := w.sup.Task(tk); err != nil {
		w.t.Error(err)
	}
}

// words are the operator's, written now.
func (w *ruleWorld) words() front.Task {
	w.seq++
	text := fmt.Sprintf("yes %d", w.seq)
	return front.Task{Thread: "J1", Text: text, Said: text, At: w.clock.Now()}
}

func (w *ruleWorld) pass() { w.clock.Advance(time.Duration(w.rng.IntN(3)) * time.Second) }

func (w *ruleWorld) requests() []string {
	var out []string
	if in, err := w.fw.Get(w.worker); err == nil {
		for _, p := range in.Pending {
			out = append(out, p.ID)
		}
	}
	return out
}

// step is one thing that happens while no turn runs.
func (w *ruleWorld) step() {
	w.pass()
	switch n := w.rng.IntN(30); {
	case n < 6:
		if len(w.requests()) < 3 {
			w.seq++
			p := worker.Permission{ID: fmt.Sprintf("p%d", w.seq), Tool: "Bash", Summary: "Bash: make deploy", Asked: w.clock.Now()}
			w.log("%s requests %s", w.worker, p.ID)
			w.fw.ask(w.worker, p)
		}
	case n < 13: // the Front passes a note on
		var left []*ruleQuestion
		for _, q := range w.questions {
			if q.note != "" && q.shown.IsZero() {
				left = append(left, q)
			}
		}
		if len(left) > 0 {
			q := left[len(left)-1] // mostly the last one: it can still be open
			if w.rng.IntN(3) == 0 {
				q = left[w.rng.IntN(len(left))]
			}
			w.log("the operator is shown %q", q.text)
			q.shown = w.clock.Now()
			w.sup.Shown(q.note)
		}
	case n < 18:
		tk := w.words()
		w.log("the operator writes %q", tk.Text)
		w.hand(tk)
	case n < 21:
		tk := w.words()
		w.log("the operator writes %q, which is held up", tk.Text)
		w.kept = append(w.kept, tk)
	case n < 24:
		if len(w.kept) > 0 {
			i := w.rng.IntN(len(w.kept))
			tk := w.kept[i]
			w.kept = slices.Delete(w.kept, i, i+1)
			w.log("%q of %s arrives", tk.Text, tk.At.Format(time.TimeOnly))
			w.hand(tk)
		}
	case n < 25:
		w.log("the Front hands over a task of its own")
		w.hand(front.Task{Thread: "J1", Text: "yes"})
	case n < 26:
		w.log("an outside system says yes")
		if err := w.sup.Wake(Wake{Thread: "J1", Text: "yes", Said: "yes"}); err != nil {
			w.t.Error(err)
		}
	case n < 29:
		w.log("eleven minutes pass")
		w.clock.Advance(11 * time.Minute)
		w.sup.Tick()
	default:
		w.log("wisp restarts")
		if err := w.sup.Close(); err != nil {
			w.t.Fatal(err)
		}
		for _, q := range w.questions {
			q.note = "" // what the Front had not passed on is lost
		}
		w.start()
	}
	w.quiet()
}

// turn is what the session does in one: anything, sensible or not.
func (w *ruleWorld) turn(call callFunc) {
	w.unread = 0
	if w.worker == "" {
		call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		w.worker = fmt.Sprintf("w-%d", w.fw.n)
	}
	for range 1 + w.rng.IntN(4) {
		w.pass()
		waiting := w.requests()
		switch n := w.rng.IntN(10); {
		case n < 2:
			w.ask(call, nil)
		case n < 5:
			if len(waiting) > 0 {
				i := w.rng.IntN(len(waiting))
				w.ask(call, waiting[i:min(len(waiting), i+1+w.rng.IntN(2))])
			}
		case n < 9:
			for _, p := range waiting {
				w.allow(call, p)
			}
		default:
			if !w.starting {
				tk := w.words()
				w.log("  during a turn the operator writes %q", tk.Text)
				w.unread++
				w.hand(tk)
			}
		}
	}
}

func (w *ruleWorld) ask(call callFunc, requests []string) {
	w.seq++
	q := &ruleQuestion{text: fmt.Sprintf("Question %d?", w.seq)}
	for _, p := range requests {
		q.requests = append(q.requests, w.worker+"/"+p)
	}
	w.questions = append(w.questions, q)
	args := map[string]any{"question": q.text, "urgency": "high"}
	if len(q.requests) > 0 {
		args["permissions"] = q.requests
	}
	if strings.HasPrefix(call("brain", "ask", args), "ERROR") {
		w.questions = w.questions[:len(w.questions)-1] // one is open
		return
	}
	w.log("  the session asks %q about %v", q.text, q.requests)
}

func (w *ruleWorld) allow(call callFunc, request string) {
	name := w.worker + "/" + request
	out := call("brain", "decide_permission", map[string]any{"worker": w.worker, "permission": request, "allow": true})
	if strings.HasPrefix(out, "ERROR") {
		w.refused++
		return
	}
	w.allowed++
	w.log("  the session allows %s: %s", name, out)
	if why := w.judge(name); why != "" && w.wrong == "" {
		w.wrong = name + " was allowed, but " + why
	}
}
