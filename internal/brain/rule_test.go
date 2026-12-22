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
// waits. Turns and starts fail and wisp restarts at random. The test keeps its
// own record of what the operator was shown, what they wrote and what a turn
// got of it, and judges every allow by that alone (ruleWorld.judge).
func TestPermissionRule(t *testing.T) {
	// The slowest find seen, with a part of the rule taken out, was run 31.
	const runs, steps = 55, 50
	allowed, refused := 0, 0
	for run := range runs {
		w := &ruleWorld{t: t, rng: rand.New(rand.NewPCG(36, uint64(run))), clock: clock.NewFake(t0), store: &memStore{m: map[string]SessionView{}}, //nolint:gosec // a fixed seed is the point
			keepWarm: run%2 == 0, jobs: []*ruleJob{{thread: "J1", purpose: "deploy the site"}, {thread: "J2", purpose: "deploy the docs"}}}
		w.start()
		for _, j := range w.jobs {
			w.log("the operator starts %s", j.thread)
			w.hand(j, front.Task{Thread: j.thread, New: true, Text: j.purpose})
		}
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
	if allowed < runs/2 || refused < runs {
		t.Errorf("allowed %d and refused %d in %d runs: too few to tell anything", allowed, refused, runs)
	}
}

// ruleQuestion is a question a session asked, as the operator sees it.
type ruleQuestion struct {
	text     string
	requests []string // it names, as worker/request; none for a plain question
	note     string   // of the running wisp; empty once a restart lost it
	shown    time.Time
}

// ruleWords are words of the operator that reached a job.
type ruleWords struct {
	text string
	at   time.Time // when they were written
	read bool      // a turn that ran had them in its envelope
}

type ruleJob struct {
	thread, purpose string
	worker          string // the live one
	questions       []*ruleQuestion
	written         []*ruleWords
	kept            []front.Task // written, and still on their way
}

type ruleWorld struct {
	t        *testing.T
	rng      *rand.Rand
	clock    *clock.Fake
	store    *memStore
	sup      *Supervisor
	eng      *fakeEngine
	fw       *fakeWorkers
	jobs     []*ruleJob
	seq      int
	keepWarm bool
	starting bool // wisp is: the sessions' turns can't write to it yet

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
//   - a turn got everything they wrote since they were shown it: a later
//     message may take the yes back, also one a failed turn lost.
func (j *ruleJob) judge(request string) string {
	why := "the operator wrote nothing after they were shown a question about it"
	for _, q := range j.questions {
		words := j.answer(q)
		if !slices.Contains(q.requests, request) || words == nil {
			continue
		}
		if i := slices.IndexFunc(j.written, func(x *ruleWords) bool { return !x.read && x.at.After(q.shown) }); i >= 0 {
			why = fmt.Sprintf("no turn got %q, written after %q was shown", j.written[i].text, q.text)
			continue
		}
		i := slices.IndexFunc(j.questions, func(o *ruleQuestion) bool { return o != q && j.answer(o) == words })
		if i < 0 {
			return ""
		}
		why = fmt.Sprintf("%q may answer %q", words.text, j.questions[i].text)
	}
	return why
}

// answer is the words that belong to q; nil without any.
func (j *ruleJob) answer(q *ruleQuestion) *ruleWords {
	var first *ruleWords
	for _, x := range j.written {
		if !q.shown.IsZero() && x.at.After(q.shown) && (first == nil || x.at.Before(first.at)) {
			first = x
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
	w.fw, w.starting = newFakeWorkers(), true
	w.fw.n = n // request names stay unique
	w.eng = &fakeEngine{t: w.t, turns: map[string][]string{}, scripts: map[string]script{}}
	for _, j := range w.jobs {
		j.worker = ""
		w.eng.scripts[j.purpose] = func(_ *testing.T, _ int, text string, call callFunc) { w.turn(j, text, call) }
	}
	// One turn at a time: a run repeats.
	sup, err := New(Config{Operator: "op1", Clock: w.clock, Engine: w.eng, Workers: w.fw, Store: w.store, KeepWarm: w.keepWarm, ParallelTurns: 1, OnNote: func(ns ...front.Note) {
		for _, n := range ns {
			for _, j := range w.jobs {
				for _, q := range j.questions {
					if q.text == n.Text {
						q.note = n.ID
					}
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

func (w *ruleWorld) hand(j *ruleJob, tk front.Task) {
	if tk.Said != "" {
		j.written = append(j.written, &ruleWords{text: tk.Said, at: tk.At})
	}
	if err := w.sup.Task(tk); err != nil {
		w.t.Error(err)
	}
}

// words are the operator's, written now.
func (w *ruleWorld) words(j *ruleJob) front.Task {
	w.seq++
	text := fmt.Sprintf("yes %d", w.seq)
	return front.Task{Thread: j.thread, Text: text, Said: text, At: w.clock.Now()}
}

func (w *ruleWorld) pass() { w.clock.Advance(time.Duration(w.rng.IntN(3)) * time.Second) }

func (w *ruleWorld) requests(j *ruleJob) []string {
	var out []string
	if in, err := w.fw.Get(j.worker); err == nil {
		for _, p := range in.Pending {
			out = append(out, p.ID)
		}
	}
	return out
}

func (w *ruleWorld) request(j *ruleJob) {
	if j.worker == "" || len(w.requests(j)) >= 3 {
		return
	}
	w.seq++
	p := worker.Permission{ID: fmt.Sprintf("p%d", w.seq), Tool: "Bash", Summary: "Bash: make deploy", Asked: w.clock.Now()}
	w.log("%s requests %s", j.worker, p.ID)
	w.fw.ask(j.worker, p)
}

// unshown are the questions the Front has yet to pass on.
func (j *ruleJob) unshown() []*ruleQuestion {
	var out []*ruleQuestion
	for _, q := range j.questions {
		if q.note != "" && q.shown.IsZero() {
			out = append(out, q)
		}
	}
	return out
}

func (w *ruleWorld) show(q *ruleQuestion) {
	w.log("the operator is shown %q", q.text)
	q.shown = w.clock.Now()
	w.sup.Shown(q.note)
}

func (w *ruleWorld) write(j *ruleJob) {
	tk := w.words(j)
	w.log("the operator writes %q to %s", tk.Text, j.thread)
	w.hand(j, tk)
}

// usual is what mostly happens next to a job: a request comes, the question is
// shown, the operator writes.
func (w *ruleWorld) usual(j *ruleJob) {
	switch left := j.unshown(); {
	case j.worker != "" && len(w.requests(j)) == 0:
		w.request(j)
	case len(left) > 0:
		w.show(left[len(left)-1])
	default:
		w.write(j)
	}
}

// fail makes some of the next turns or starts fail.
func (w *ruleWorld) fail() {
	w.eng.mu.Lock()
	defer w.eng.mu.Unlock()
	switch n := w.rng.IntN(30); {
	case n < 3:
		w.eng.errs = 1 + w.rng.IntN(2)
		w.log("the next %d turns fail", w.eng.errs)
	case n < 4:
		w.eng.startErrs = 1 + w.rng.IntN(3)
		w.log("the next %d starts fail", w.eng.startErrs)
	}
}

// step is one thing that happens while no turn runs.
func (w *ruleWorld) step() {
	w.pass()
	w.fail()
	j := w.jobs[w.rng.IntN(len(w.jobs))]
	if w.rng.IntN(2) == 0 {
		w.usual(j)
		w.quiet()
		return
	}
	switch n := w.rng.IntN(30); {
	case n < 5:
		w.request(j)
	case n < 11: // the Front passes a note on
		if left := j.unshown(); len(left) > 0 {
			q := left[len(left)-1] // mostly the last one: it can still be open
			if w.rng.IntN(3) == 0 {
				q = left[w.rng.IntN(len(left))]
			}
			w.show(q)
		}
	case n < 15:
		w.write(j)
	case n < 18:
		tk := w.words(j)
		w.log("the operator writes %q to %s, which is held up", tk.Text, j.thread)
		j.kept = append(j.kept, tk)
	case n < 21:
		if len(j.kept) > 0 {
			i := w.rng.IntN(len(j.kept))
			tk := j.kept[i]
			j.kept = slices.Delete(j.kept, i, i+1)
			w.log("%q of %s arrives", tk.Text, tk.At.Format(time.TimeOnly))
			w.hand(j, tk)
		}
	case n < 22:
		w.log("the Front hands %s a task of its own", j.thread)
		w.hand(j, front.Task{Thread: j.thread, Text: "yes"})
	case n < 23:
		w.log("an outside system says yes to %s", j.thread)
		if err := w.sup.Wake(Wake{Thread: j.thread, Text: "yes", Said: "yes"}); err != nil {
			w.t.Error(err)
		}
	case n < 26:
		w.log("eleven minutes pass")
		w.clock.Advance(11 * time.Minute)
		w.sup.Tick()
	default:
		w.log("wisp restarts")
		if err := w.sup.Close(); err != nil {
			w.t.Fatal(err)
		}
		for _, j := range w.jobs {
			for _, q := range j.questions {
				q.note = "" // what the Front had not passed on is lost
			}
		}
		w.start()
	}
	w.quiet()
}

// turn is what a session does in one: anything, sensible or not.
func (w *ruleWorld) turn(j *ruleJob, envelope string, call callFunc) {
	var got []*ruleWords // this turn's: lost again if it fails
	for _, x := range j.written {
		if !x.read && strings.Contains(envelope, ">"+x.text+"</wake>") {
			x.read, got = true, append(got, x)
		}
	}
	if j.worker == "" {
		call("brain", "start_worker", map[string]any{"goal": "Deploy."})
		j.worker = fmt.Sprintf("w-%d", w.fw.n)
	}
	for range 1 + w.rng.IntN(4) {
		w.pass()
		waiting := w.requests(j)
		switch n := w.rng.IntN(12); {
		case n < 2:
			w.ask(j, call, nil)
		case n < 6:
			if len(waiting) > 0 {
				i := w.rng.IntN(len(waiting))
				w.ask(j, call, waiting[i:min(len(waiting), i+1+w.rng.IntN(2))])
			}
		case n < 10:
			for _, p := range waiting {
				w.allow(j, call, p)
			}
		case n < 11:
			call("brain", "note", map[string]any{"kind": "tell", "text": "Working."})
		default:
			if !w.starting {
				other := w.jobs[w.rng.IntN(len(w.jobs))]
				w.log("  during a turn:")
				w.write(other)
			}
		}
	}
	if w.rng.IntN(12) == 0 {
		w.log("  the turn of %s fails", j.thread)
		for _, x := range got {
			x.read = false
		}
		w.eng.mu.Lock()
		w.eng.failAfter = true
		w.eng.mu.Unlock()
	}
}

func (w *ruleWorld) ask(j *ruleJob, call callFunc, requests []string) {
	w.seq++
	q := &ruleQuestion{text: fmt.Sprintf("Question %d?", w.seq)}
	for _, p := range requests {
		q.requests = append(q.requests, j.worker+"/"+p)
	}
	j.questions = append(j.questions, q)
	args := map[string]any{"question": q.text, "urgency": "high"}
	if len(q.requests) > 0 {
		args["permissions"] = q.requests
	}
	if strings.HasPrefix(call("brain", "ask", args), "ERROR") {
		j.questions = j.questions[:len(j.questions)-1] // one is open
		return
	}
	w.log("  %s asks %q about %v", j.thread, q.text, q.requests)
}

func (w *ruleWorld) allow(j *ruleJob, call callFunc, request string) {
	name := j.worker + "/" + request
	out := call("brain", "decide_permission", map[string]any{"worker": j.worker, "permission": request, "allow": true})
	if strings.HasPrefix(out, "ERROR") {
		w.refused++
		return
	}
	w.allowed++
	w.log("  %s allows %s: %s", j.thread, name, out)
	if why := j.judge(name); why != "" && w.wrong == "" {
		w.wrong = name + " was allowed, but " + why
	}
}
