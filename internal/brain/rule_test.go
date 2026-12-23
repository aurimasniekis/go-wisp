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
// waits. Turns and starts fail, conversations are lost or compacted and wisp
// restarts at random. The test keeps its own record of what the operator was
// shown, what they wrote, what they sent it as a reply to and which process got
// it, and judges every allow by that alone (ruleJob.judge).
func TestPermissionRule(t *testing.T) {
	// A compaction, a lost conversation, a yes kept past its process or one not
	// taken back, words that were overtaken, lost or written in the same second
	// and a given-up question's mark used up by a reply to the next one show
	// within these runs. Rarer parts of the rule can take longer or never show
	// here: their own tests cover them.
	const runs, steps = 200, 50
	allowed, refused := 0, 0
	for run := range runs {
		w := &ruleWorld{t: t, rng: rand.New(rand.NewPCG(36, uint64(run))), clock: clock.NewFake(t0), store: &memStore{m: map[string]SessionView{}}, //nolint:gosec // a fixed seed is the point
			keepWarm: run%2 == 0, jobs: []*ruleJob{{thread: "J1", purpose: "deploy the site"}, {thread: "J2", purpose: "deploy the docs"}}}
		w.jobs[0].other, w.jobs[1].other = w.jobs[1], w.jobs[0]
		for _, j := range w.jobs {
			j.w = w
		}
		w.start()
		for _, j := range w.jobs {
			w.log("the operator starts %s", j.thread)
			w.hand(j, ruleTask{task: front.Task{Thread: j.thread, New: true, Text: j.purpose}})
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
	job      *ruleJob
	shown    time.Time // in whole seconds, as ruleWords.at
	expires  time.Time
	// checks are the notes that asked which question they meant, checked when
	// each of the first ones was shown.
	checks  []string
	checked []time.Time
}

// ruleWords are words of the operator that reached a job.
type ruleWords struct {
	text string
	// at is when they were written, in whole seconds, as Telegram tells it:
	// within one second nobody can say what came first.
	at   time.Time
	read bool // a turn that ran had them in its envelope
	proc int  // the process that ran it
	// forgotten says that process may not have them any more.
	forgotten bool
	// reply says they were sent as a reply, to question to; to is nil for a
	// reply to anything else.
	reply bool
	to    *ruleQuestion
	// maybe says that another job may have had a question then that a plain
	// message could be meant for, rival which one surely was open.
	maybe bool
	rival *ruleQuestion
	// last says to was the latest question of its job then, the one that can
	// be open. A reply without it answers nothing that is open.
	last bool
}

type ruleJob struct {
	thread, purpose string
	worker          string // the live one
	other           *ruleJob
	w               *ruleWorld
	questions       []*ruleQuestion
	written         []*ruleWords
	kept            []ruleTask // written, and still on their way
	// proc numbers its latest process; forgets says that one's running turn
	// compacted its conversation or began it afresh.
	proc    int
	forgets bool
	// ownTask is when it last got words that weren't the operator's, which can
	// close a question too.
	ownTask time.Time
	compact func() // the process's
}

// ruleTask is words on their way to a job.
type ruleTask struct {
	task  front.Task
	reply bool
	to    *ruleQuestion
	last  bool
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
	procs    int
	starting bool // wisp is: the sessions' turns can't write to it yet

	allowed, refused int
	history          []string
	wrong            string
}

// judge says why a request may not be allowed now; empty when it may.
//
// The words that belong to a question are the first the operator wrote after
// they were shown it, leaving out replies to anything else. A request may be
// allowed only if
//   - a question that names it was shown, and has such words, which they did not
//     write before a reply that answers nothing open and reached wisp first: it
//     may be their "no";
//   - those words are a reply to that question, or belong to no other question
//     too: with two unanswered, a plain "yes" may be meant for either;
//   - no reply reached wisp after those words: it may be a "no" to the question
//     they just answered;
//   - those words are newer than all they wrote after they were shown it that
//     reached wisp before them;
//   - those words are a reply, or no other job had a question open then that
//     they were shown, or reminded of, in the hour before, or they came after
//     wisp's note that asked which one they meant, and that question had been
//     shown before the note. Words that don't count for that are not the answer;
//   - nor did words that were written before others wisp had by then, from the
//     answer on: the session would take them for the last ones;
//   - the process that asks to allow it got everything they wrote since they
//     were shown it, also what answers nothing: any of it may be a "no", and
//     claude can fail to write it to the transcript the next process resumes;
//   - and got it where it still has it: not before its conversation was
//     compacted, nor in a turn that compacted it or began it afresh, as the
//     model then may not know what they answered.
func (j *ruleJob) judge(request string) string {
	why := j.judgeBy(request, j.overtaken)
	if why == "" {
		return ""
	}
	// Words that may have been meant for another job's question, also only those
	// from before one of the notes that asked which one they meant.
	if why = j.judgeBy(request, func(x *ruleWords) bool { return j.unclear(x, time.Time{}) }); why == "" {
		return ""
	}
	for _, q := range j.questions {
		for _, c := range q.checked {
			if j.judgeBy(request, func(x *ruleWords) bool { return j.unclear(x, c) }) == "" {
				return ""
			}
		}
	}
	return why
}

func (j *ruleJob) judgeBy(request string, skip func(*ruleWords) bool) string {
	why := "the operator wrote nothing after they were shown a question about it"
	for _, q := range j.questions {
		words := j.answer(q, skip)
		if !slices.Contains(q.requests, request) || words == nil {
			continue
		}
		if r := words.rival; r != nil && !words.reply && !q.askedWhich(words.at, r) && !r.answeredBy(words, words.at) {
			why = fmt.Sprintf("%q may be meant for %q of another job", words.text, r.text)
			continue
		}
		// written is in the order wisp got the words.
		got := slices.Index(j.written, words)
		if i := slices.IndexFunc(j.written[:got], func(x *ruleWords) bool {
			return x.at.After(q.shown) && !words.at.After(x.at)
		}); i >= 0 {
			why = fmt.Sprintf("%q, the answer to %q, came after %q, which is not older", words.text, q.text, j.written[i].text)
			continue
		}
		if i := slices.IndexFunc(j.written[got+1:], func(x *ruleWords) bool { return x.reply }); i >= 0 {
			why = fmt.Sprintf("the reply %q came after %q, the answer to %q", j.written[got+1+i].text, words.text, q.text)
			continue
		}
		if i := slices.IndexFunc(j.written[got+1:], func(x *ruleWords) bool {
			return slices.ContainsFunc(j.written[got:slices.Index(j.written, x)], func(o *ruleWords) bool { return !x.at.After(o.at) })
		}); i >= 0 {
			why = fmt.Sprintf("%q came late, after %q, the answer to %q", j.written[got+1+i].text, words.text, q.text)
			continue
		}
		missing := ""
		for _, x := range j.written {
			if x.at.After(q.shown) && (!x.read || x.forgotten || x.proc != j.proc) {
				missing = x.text
			}
		}
		if missing != "" {
			why = fmt.Sprintf("this process does not have %q, written after %q was shown", missing, q.text)
			continue
		}
		i := slices.IndexFunc(j.questions, func(o *ruleQuestion) bool { return o != q && j.answer(o, nil) == words })
		if words.reply || i < 0 {
			return ""
		}
		why = fmt.Sprintf("%q may answer %q", words.text, j.questions[i].text)
	}
	return why
}

// answeredBy says words other than x, written by at, that reached the question's
// job may have closed it.
func (q *ruleQuestion) answeredBy(x *ruleWords, at time.Time) bool {
	return slices.ContainsFunc(q.job.written, func(o *ruleWords) bool { return o != x && !o.at.Before(q.shown) && !o.at.After(at) })
}

// askedWhich says a note asked which question they meant before at, r being one
// that was shown before the note, if given.
func (q *ruleQuestion) askedWhich(at time.Time, r *ruleQuestion) bool {
	return slices.ContainsFunc(q.checked, func(c time.Time) bool { return at.After(c) && (r == nil || r.shown.Before(c)) })
}

// lastShown is when it was last shown, a note that names it included.
func (q *ruleQuestion) lastShown() time.Time {
	if n := len(q.checked); n > 0 {
		return q.checked[n-1]
	}
	return q.shown
}

// openTo returns the job's question that was surely open as words were written at
// at, and shown in the hour before.
func (j *ruleJob) openTo(at time.Time) *ruleQuestion {
	if len(j.questions) == 0 {
		return nil
	}
	q := j.questions[len(j.questions)-1]
	if q.note == "" || q.shown.IsZero() || q.shown.After(at) || !j.w.clock.Now().Before(q.expires) || at.Sub(q.lastShown()) > time.Hour || q.answeredBy(nil, at) || !j.ownTask.Before(q.shown) {
		return nil
	}
	return q
}

// mayWait says the job may have a question waiting for an answer, as wisp shows
// its sessions: it only excuses, and never convicts.
func (w *ruleWorld) mayWait(j *ruleJob) bool {
	return slices.ContainsFunc(w.sup.Sessions(), func(v SessionView) bool {
		return v.Thread == j.thread && (v.Question != nil && !v.Question.Shown.IsZero() || v.RanOut != "")
	})
}

// closedSince says a question of the job was shown by at and may have been
// closed since, by later words that came first: it only excuses too.
func (j *ruleJob) closedSince(at time.Time) bool {
	return slices.ContainsFunc(j.questions, func(q *ruleQuestion) bool { return !q.shown.IsZero() && !q.shown.After(at) }) &&
		(!j.ownTask.Before(at) || slices.ContainsFunc(j.written, func(o *ruleWords) bool { return !o.at.Before(at) }))
}

// unchecked says plain words written at at may come before the operator was
// asked which question the ones before them meant: until then none count.
func (j *ruleJob) unchecked(at time.Time) bool {
	if len(j.questions) == 0 {
		return false
	}
	q := j.questions[len(j.questions)-1]
	since := q.shown
	for _, c := range q.checked {
		if at.After(c) {
			since = c
		}
	}
	return !q.shown.IsZero() && slices.ContainsFunc(j.written, func(o *ruleWords) bool {
		return o.maybe && !o.reply && o.at.After(since)
	})
}

// unclear says x may have answered nothing: it may have been meant for another
// job's question, unless they were asked about that at asked, or was overtaken by
// words that answered nothing.
func (j *ruleJob) unclear(x *ruleWords, asked time.Time) bool {
	return x.maybe && !x.reply && (asked.IsZero() || !x.at.After(asked)) || j.overtaken(x) || slices.ContainsFunc(j.written[:slices.Index(j.written, x)], func(o *ruleWords) bool {
		return !x.at.After(o.at) && j.unclear(o, asked)
	})
}

// overtaken says a reply that answers nothing open, written no earlier than x,
// reached wisp before it.
func (j *ruleJob) overtaken(x *ruleWords) bool {
	return slices.ContainsFunc(j.written[:slices.Index(j.written, x)], func(r *ruleWords) bool {
		return r.reply && !r.last && !x.at.After(r.at)
	})
}

// answer is the words that belong to q, nil without any, leaving out those
// that skip, where given, names.
func (j *ruleJob) answer(q *ruleQuestion, skip func(*ruleWords) bool) *ruleWords {
	var first *ruleWords
	for _, x := range j.written {
		if !q.shown.IsZero() && x.at.After(q.shown) && (!x.reply || x.to == q) && (skip == nil || !skip(x)) && (first == nil || x.at.Before(first.at)) {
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
	sup, err := New(Config{Operator: "op1", Clock: w.clock, Engine: ruleEngine{w, w.eng}, Workers: w.fw, Store: w.store, KeepWarm: w.keepWarm, ParallelTurns: 1, OnNote: func(ns ...front.Note) {
		for _, n := range ns {
			for _, j := range w.jobs {
				for _, q := range j.questions {
					switch {
					case q.text == n.Text:
						q.note = n.ID
					case n.Reminds != "" && n.Reminds == q.note && strings.Contains(n.Text, "another question"):
						q.checks = append(q.checks, n.ID)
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

// ruleEngine numbers the processes of the jobs and begins some resumed
// conversations afresh.
type ruleEngine struct {
	w   *ruleWorld
	eng *fakeEngine
}

func (e ruleEngine) Start(ctx context.Context, spec StartSpec) (Conversation, error) {
	i := slices.IndexFunc(e.w.jobs, func(j *ruleJob) bool { return j.thread == spec.Thread })
	if i < 0 || spec.Servers["brain"] == nil {
		return e.eng.Start(ctx, spec) // the advisor's
	}
	j, compacting := e.w.jobs[i], spec.Compacting
	compact := func() {
		e.w.log("  the conversation of %s is compacted", j.thread)
		j.forget()
		compacting()
	}
	spec.Compacting = compact
	c, err := e.eng.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	e.w.procs++
	j.proc, j.compact, j.forgets = e.w.procs, compact, false
	if spec.Resume != "" && e.w.rng.IntN(12) == 0 {
		e.w.log("  the conversation of %s is lost", j.thread)
		j.forget()
		return afreshConv{c}, nil
	}
	return c, nil
}

// forget takes from the job's process what it had of the operator's words,
// and what its running turn brings.
func (j *ruleJob) forget() {
	j.forgets = true
	for _, x := range j.written {
		x.forgotten = x.forgotten || x.read
	}
}

func (w *ruleWorld) quiet() {
	ctx, cancel := context.WithTimeout(w.t.Context(), 10*time.Second)
	defer cancel()
	if err := w.sup.Quiet(ctx); err != nil {
		w.t.Fatal("not quiet:", err)
	}
}

func (w *ruleWorld) hand(j *ruleJob, tk ruleTask) {
	if tk.task.Said != "" {
		at := tk.task.At.Truncate(time.Second)
		j.written = append(j.written, &ruleWords{text: tk.task.Said, at: at, reply: tk.reply, to: tk.to, last: tk.last, maybe: w.mayWait(j.other) || j.other.closedSince(at) || j.unchecked(at), rival: j.other.openTo(at)})
	} else if !tk.task.New {
		j.ownTask = j.w.clock.Now()
	}
	if err := w.sup.Task(tk.task); err != nil {
		w.t.Error(err)
	}
}

// words are the operator's, written now: half of them as a reply, and half on
// Telegram, which gives the time in whole seconds.
func (w *ruleWorld) words(j *ruleJob) ruleTask {
	w.seq++
	text := fmt.Sprintf("yes %d", w.seq)
	// Re is the message's id, so that words a job hears twice are known again.
	out := ruleTask{task: front.Task{Re: fmt.Sprintf("tg-%d", w.seq+100), Thread: j.thread, Text: text, Said: text, At: w.clock.Now()}}
	if w.rng.IntN(2) == 0 {
		out.task.At = out.task.At.Truncate(time.Second)
	}
	if w.rng.IntN(2) == 0 {
		return out
	}
	// Only what they were shown can be replied to: mostly the job's last
	// question, which can still be open, else any of either job's, or a
	// message that was no question.
	out.reply, out.task.ReplyTo = true, "tg-7"
	var own, all []*ruleQuestion
	for _, o := range w.jobs {
		for _, q := range o.questions {
			if !q.shown.IsZero() {
				all = append(all, q)
				if o == j {
					own = append(own, q)
				}
			}
		}
	}
	switch n := w.rng.IntN(8); {
	case n < 6 && len(own) > 0:
		out.to = own[len(own)-1]
	case n < 7 && len(all) > 0:
		out.to = all[w.rng.IntN(len(all))]
	}
	if out.to != nil {
		if !out.task.At.Truncate(time.Second).After(out.to.shown) { // nobody replies to what they have yet to see
			w.clock.Advance(time.Second)
			out.task.At = out.task.At.Add(time.Second)
		}
		out.task.ReplyTo = out.to.note
		out.last = len(j.questions) > 0 && j.questions[len(j.questions)-1] == out.to
	}
	return out
}

// say describes words in a run's history.
func (tk ruleTask) say() string {
	switch {
	case !tk.reply:
		return fmt.Sprintf("%q", tk.task.Text)
	case tk.to == nil:
		return fmt.Sprintf("%q, as a reply to another message,", tk.task.Text)
	}
	return fmt.Sprintf("%q, as a reply to %q,", tk.task.Text, tk.to.text)
}

func (w *ruleWorld) pass() { w.clock.Advance(time.Duration(w.rng.IntN(6)) * 400 * time.Millisecond) }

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
	q.shown = w.clock.Now().Truncate(time.Second)
	w.sup.Shown(q.note)
}

// showCheck passes on the notes that ask which question they meant.
func (w *ruleWorld) showCheck(j *ruleJob) bool {
	for _, q := range j.questions {
		if n := len(q.checked); n < len(q.checks) {
			w.log("the operator is asked which question they meant, for %q", q.text)
			q.checked = append(q.checked, w.clock.Now().Truncate(time.Second))
			w.sup.Shown(q.checks[n])
			return true
		}
	}
	return false
}

func (w *ruleWorld) write(j *ruleJob) {
	tk := w.words(j)
	w.log("the operator writes %s to %s", tk.say(), j.thread)
	w.hand(j, tk)
}

// usual is what mostly happens next to a job: a request comes, the question is
// shown, the operator writes.
func (w *ruleWorld) usual(j *ruleJob) {
	switch left := j.unshown(); {
	case w.rng.IntN(2) == 0 && w.showCheck(j):
	case j.worker != "" && len(w.requests(j)) == 0:
		w.request(j)
	case len(left) > 0:
		w.show(left[len(left)-1])
	default:
		w.write(j)
	}
}

// waits lets what both jobs ask stay open for a while before the operator writes
// to one of them. Some of the words are held up: later ones to the other job
// come first, or the other job asks something in between.
func (w *ruleWorld) waits(j *ruleJob) {
	for _, x := range w.jobs {
		if left := x.unshown(); len(left) > 0 {
			w.show(left[len(left)-1])
		}
	}
	d := []time.Duration{0, 11 * time.Minute, 50 * time.Minute, 65 * time.Minute}[w.rng.IntN(4)]
	w.log("%s pass", d)
	w.clock.Advance(time.Second + d)
	w.sup.Tick()
	w.quiet()
	plain := func(x *ruleJob) ruleTask {
		w.seq++
		text := fmt.Sprintf("yes %d", w.seq)
		return ruleTask{task: front.Task{Re: fmt.Sprintf("tg-%d", w.seq+100), Thread: x.thread, Text: text, Said: text, At: w.clock.Now()}}
	}
	tk := plain(j)
	w.log("the operator writes %s to %s", tk.say(), j.thread)
	if w.rng.IntN(3) == 0 {
		w.clock.Advance(time.Second)
		late := plain(j.other)
		w.log("and %s to %s, which comes first", late.say(), j.other.thread)
		w.hand(j.other, late)
		w.quiet()
	}
	w.hand(j, tk)
	w.quiet()
	w.clock.Advance(time.Second)
	if !w.showCheck(j) {
		return
	}
	w.clock.Advance(time.Second)
	if left := j.other.unshown(); len(left) > 0 {
		w.show(left[len(left)-1])
		w.clock.Advance(time.Second)
	}
	again := plain(j)
	w.log("the operator writes %s to %s", again.say(), j.thread)
	w.hand(j, again)
}

// fail makes some of the next turns or starts fail.
func (w *ruleWorld) fail() {
	w.eng.mu.Lock()
	defer w.eng.mu.Unlock()
	switch n := w.rng.IntN(30); {
	case n == 4:
		w.eng.compact = true
		w.log("the next turn compacts")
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
	if w.rng.IntN(8) == 0 {
		w.waits(j)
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
		w.log("the operator writes %s to %s, which is held up", tk.say(), j.thread)
		switch w.rng.IntN(4) {
		case 0:
			j.kept = append(j.kept, tk)
		case 1: // their answer overtakes them, and one turn gets both
			w.pass()
			w.sup.Batch(func() {
				w.write(j)
				w.log("%q of %s arrives", tk.task.Text, tk.task.At.Format(time.TimeOnly))
				w.hand(j, tk)
			})
		default: // a "no" to something else overtakes them
			j.kept = append(j.kept, tk)
			w.pass()
			no := w.words(j)
			no.reply, no.task.ReplyTo, no.to, no.last = true, "tg-7", nil, false
			w.log("the operator writes %s to %s", no.say(), j.thread)
			w.hand(j, no)
		}
	case n < 21:
		if len(j.kept) > 0 {
			i := w.rng.IntN(len(j.kept))
			tk := j.kept[i]
			j.kept = slices.Delete(j.kept, i, i+1)
			w.log("%q of %s arrives", tk.task.Text, tk.task.At.Format(time.TimeOnly))
			w.hand(j, tk)
		}
	case n < 22:
		w.log("the Front hands %s a task of its own", j.thread)
		w.hand(j, ruleTask{task: front.Task{Thread: j.thread, Text: "yes"}})
	case n < 23:
		w.log("an outside system says yes to %s", j.thread)
		if err := w.sup.Wake(Wake{Thread: j.thread, Text: "yes", Said: "yes"}); err != nil {
			w.t.Error(err)
		}
	case n < 27:
		if w.rng.IntN(4) == 0 {
			w.log("an hour passes")
			w.clock.Advance(time.Hour)
		} else {
			w.log("eleven minutes pass")
			w.clock.Advance(11 * time.Minute)
		}
		w.sup.Tick()
	default:
		w.log("wisp restarts")
		if err := w.sup.Close(); err != nil {
			w.t.Fatal(err)
		}
		w.start() // the Front keeps the notes it has not passed on
	}
	w.quiet()
}

// turn is what a session does in one: anything, sensible or not.
func (w *ruleWorld) turn(j *ruleJob, envelope string, call callFunc) {
	var got []*ruleWords // this turn's: lost again if it fails
	for _, x := range j.written {
		// Words can be given again. A reply's wake explains itself after them.
		if strings.Contains(envelope, ">"+x.text+"</wake>") || strings.Contains(envelope, ">"+x.text+"\n<reply>") {
			x.read, got = true, append(got, x)
			x.proc, x.forgotten = j.proc, j.forgets
		}
	}
	if j.worker == "" {
		call("brain", "start_worker", map[string]any{"goal": "Deploy."})
		j.worker = fmt.Sprintf("w-%d", w.fw.n)
	}
	for range 1 + w.rng.IntN(4) {
		w.pass()
		waiting := w.requests(j)
		switch n := w.rng.IntN(13); {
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
		case n < 12:
			j.compact()
		default:
			if !w.starting {
				// Mostly the job's own: only its process has the words it keeps.
				target := j
				if w.rng.IntN(3) == 0 {
					target = w.jobs[w.rng.IntN(len(w.jobs))]
				}
				w.log("  during a turn:")
				w.write(target)
			}
		}
	}
	j.forgets = false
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
	q := &ruleQuestion{text: fmt.Sprintf("Question %d?", w.seq), job: j, expires: w.clock.Now().Add(10 * time.Minute)}
	for _, p := range requests {
		q.requests = append(q.requests, j.worker+"/"+p)
	}
	j.questions = append(j.questions, q)
	args := map[string]any{"question": q.text, "urgency": "high"}
	if w.rng.IntN(3) == 0 { // it can still be open an hour after it was shown
		q.expires, args["wait_minutes"] = w.clock.Now().Add(5*time.Hour), 300
	}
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
