package brain

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// gate holds turns until they are let go, and counts how many run.
type gate struct {
	mu            sync.Mutex
	running, most int
	entered       chan string
	free          chan struct{}
}

// newGate holds the turns of r from now on; "job" is a job that is told of.
func newGate(r *rig) *gate {
	r.on("job", tell)
	g := &gate{entered: make(chan string, 1000), free: make(chan struct{})}
	r.eng.block = func(ctx context.Context, thread string) {
		g.mu.Lock()
		g.running++
		g.most = max(g.most, g.running)
		g.mu.Unlock()
		g.entered <- thread
		select {
		case <-g.free:
		case <-ctx.Done():
		}
		g.mu.Lock()
		g.running--
		g.mu.Unlock()
	}
	return g
}

// next is the thread of the next turn to run.
func (g *gate) next(t *testing.T) string {
	t.Helper()
	select {
	case th := <-g.entered:
		return th
	case <-time.After(5 * time.Second):
		t.Fatal("no turn started")
		return ""
	}
}

// tell answers the operator, so a turn needs no rescue.
func tell(_ *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
	call("brain", "note", map[string]any{"kind": "tell", "text": "Done."})
}

func (r *rig) give(t *testing.T, tk front.Task) {
	t.Helper()
	if err := r.sup.Task(tk); err != nil {
		t.Fatal(err)
	}
}

// TestQueueOrder: the turns over the limit wait, in order, and then run; what
// comes meanwhile joins the waiting turn, a cancellation too.
func TestQueueOrder(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1})
	g := newGate(r)
	for i := range 4 {
		r.give(t, front.Task{Thread: fmt.Sprint("J", i), New: true, Text: fmt.Sprint("job ", i)})
	}
	if th := g.next(t); th != "J0" {
		t.Fatalf("%s runs first", th)
	}
	for i, want := range []string{StateActive, StateQueued, StateQueued, StateQueued} {
		if s := r.session(t, fmt.Sprint("J", i)); s.State != want || want == StateQueued && len(s.Pending) != 1 {
			t.Errorf("J%d = %s with %d wakes, want %s", i, s.State, len(s.Pending), want)
		}
	}
	r.give(t, front.Task{Thread: "J2", Text: "never mind, don't do it"})
	r.give(t, front.Task{Thread: "J0", Text: "one more thing"}) // behind the others
	for _, want := range []string{"J1", "J2", "J3", "J0"} {
		g.free <- struct{}{}
		if th := g.next(t); th != want {
			t.Fatalf("%s runs, want %s", th, want)
		}
	}
	g.free <- struct{}{}
	r.quiet(t)
	if env := r.envelopes("J2"); len(env) != 1 || !strings.Contains(env[0], "job 2") || !strings.Contains(env[0], "never mind") {
		t.Errorf("J2 = %q, want the job and its cancellation in one turn", env)
	}
	if g.most != 1 {
		t.Errorf("%d turns at once", g.most)
	}
}

// TestQueueRestart: a turn that waits comes again after a shutdown, once, and
// is not taken for one that was cut.
func TestQueueRestart(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st, ParallelTurns: 1})
	g := newGate(r)
	r.give(t, front.Task{Thread: "J1", New: true, Text: "first job"})
	g.next(t)
	r.give(t, front.Task{Thread: "J2", New: true, Text: "second job"})
	// A killed wisp finds it too: it is saved before the shutdown.
	for deadline := time.Now().Add(5 * time.Second); st.get("J2").State != StateQueued; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("saved = %+v", st.get("J2"))
		}
	}
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(r.envelopes("J2")); n != 0 {
		t.Fatalf("%d turns of J2 while closing", n)
	}
	// Late: it must not empty what was saved.
	_ = r.sup.Wake(Wake{Origin: OriginAPI, Thread: "J2", Text: "late"})
	if v := st.get("J2"); v.State != StateQueued || v.Interrupted || len(v.Pending) != 1 {
		t.Fatalf("saved = %+v", v)
	}
	if s := r.session(t, "J2"); len(s.Pending) == 0 {
		t.Fatal("the closed supervisor dropped the wakes")
	}

	again := newRig(t, Config{Store: st, ParallelTurns: 1})
	again.on("job", tell)
	again.quiet(t)
	for th, text := range map[string]string{"J1": "first job", "J2": "second job"} {
		env := again.envelopes(th)
		if len(env) == 0 || strings.Count(strings.Join(env, ""), "<wake origin=\"front\"") != 1 || !strings.Contains(env[0], text) {
			t.Fatalf("%s = %q", th, env)
		}
		if cut := strings.Contains(env[0], "cut short"); cut != (th == "J1") {
			t.Errorf("%s: cut short = %v", th, cut)
		}
	}
}

// TestQueueQuestion: an answer that waits for its turn is an answer, though
// the question's time runs out meanwhile; the restored session has it too.
func TestQueueQuestion(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st, ParallelTurns: 1})
	r.on("paint the fence", func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "ask", map[string]any{"question": "Which colour?", "urgency": "high"})
			return
		}
		call("brain", "note", map[string]any{"kind": "tell", "text": "Painted."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "paint the fence"})
	g := newGate(r)
	r.give(t, front.Task{Thread: "J2", New: true, Text: "a long job"})
	g.next(t)
	r.give(t, front.Task{Thread: "J1", Text: "green"})
	r.clock.Advance(time.Hour)
	r.sup.Tick()
	if s := r.session(t, "J1"); s.State != StateQueued || s.Question == nil || len(s.Pending) != 1 {
		t.Fatalf("J1 = %+v", s)
	}
	if next, ok := r.sup.NextDue(); ok && !next.After(r.clock.Now()) {
		t.Fatal("the question is due all the time: Run would spin")
	}
	g.free <- struct{}{}
	g.next(t)
	g.free <- struct{}{}
	r.quiet(t)
	if it := r.of("brain.ask_end"); len(it) != 1 || data(t, it[0])["outcome"] != "answered" {
		t.Fatalf("ask_end = %+v", it)
	}
}

// TestQueueRetry: a reminder that comes due while no turn may start waits, and
// its failed start is retried as before.
func TestQueueRetry(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1})
	r.on("remind me", remind("call the dentist"))
	r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me"})
	g := newGate(r)
	r.give(t, front.Task{Thread: "J2", New: true, Text: "a long job"})
	g.next(t)
	r.clock.Advance(5 * time.Minute)
	r.sup.Tick()
	if s := r.session(t, "J1"); s.State != StateQueued || len(s.Timers) != 0 || len(s.Pending) != 1 || s.Retries != 0 {
		t.Fatalf("J1 = %+v", s)
	}
	r.failStarts(1)
	g.free <- struct{}{}
	r.quiet(t)
	if s := r.session(t, "J1"); s.State != StateIdle || s.Retries != 1 || !s.RetryAt.Equal(r.clock.Now().Add(time.Minute)) {
		t.Fatalf("J1 = %+v", s)
	}
	r.clock.Advance(time.Minute)
	r.sup.Tick()
	g.next(t)
	g.free <- struct{}{}
	r.quiet(t)
	if env := r.envelopes("J1"); len(env) != 2 || !strings.Contains(env[1], "call the dentist") {
		t.Fatalf("J1 = %q", env)
	}
}

// TestQueueAdvice: a turn that waits for the advisor does not wait for the
// other turns, so it can't block itself.
func TestQueueAdvice(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1})
	r.eng.answers = map[string]string{"<problem>": "Use the calendar."}
	r.on("book the table", func(t *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
		if out := call("brain", "stuck", map[string]any{"problem": "no phone"}); !strings.Contains(out, "Use the calendar.") {
			t.Errorf("stuck = %s", out)
		}
		tellAndFinish(t, 1, "", call)
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "book the table"})
	// The Front's advice comes while a turn runs, too.
	g := newGate(r)
	r.give(t, front.Task{Thread: "J2", New: true, Text: "a long job"})
	g.next(t)
	if _, _, err := r.sup.Consult(t.Context(), "advise", "<problem>x</problem>"); err != nil {
		t.Error(err)
	}
	g.free <- struct{}{}
	r.quiet(t)
}

// TestQueuePermission: the operator's words that waited for a turn since
// before a permission was asked do not allow it.
func TestQueuePermission(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw, ParallelTurns: 1})
	var allow string
	r.on("deploy the site", func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
			call("brain", "note", map[string]any{"kind": "tell", "text": "On it."})
			return
		}
		allow = call("brain", "decide_permission", map[string]any{"worker": "w-1", "permission": "p1", "allow": true})
		call("brain", "note", map[string]any{"kind": "tell", "text": "Asked."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
	g := newGate(r)
	r.give(t, front.Task{Thread: "J2", New: true, Text: "a long job"})
	g.next(t)
	r.clock.Advance(time.Minute)
	r.give(t, front.Task{Thread: "J1", Text: "yes, and tell Tom"})
	r.clock.Advance(time.Minute)
	perm := worker.Permission{ID: "p1", Tool: "Bash", Summary: "Bash: make deploy", Asked: r.clock.Now()}
	ev := fw.event(worker.EventBlocked, "w-1", func(in *worker.Info) { in.Pending = []worker.Permission{perm} })
	ev.Kind, ev.Permission = worker.EventPermission, &perm
	fw.fn(ev)
	r.clock.Advance(time.Minute)
	g.free <- struct{}{}
	g.next(t)
	g.free <- struct{}{}
	r.quiet(t)
	if !strings.Contains(allow, "needs the operator's answer") || len(fw.decided) != 0 {
		t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
	}
}

// TestQueuePermissionTime: a permission's time stands still while its request
// or the operator's answer waits in line or is handled, and runs while the
// session waits for them; an answer in time allows it after the wait.
func TestQueuePermissionTime(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw, ParallelTurns: 1})
	var allow string
	r.on("deploy the site", func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		switch n {
		case 1:
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
			call("brain", "note", map[string]any{"kind": "tell", "text": "On it."})
		case 2:
			call("brain", "ask", map[string]any{"question": "It wants to deploy. Go ahead?", "urgency": "high"})
		case 3:
			allow = call("brain", "decide_permission", map[string]any{"worker": "w-1", "permission": "p1", "allow": true})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
	busy := func(want bool, when string) {
		t.Helper()
		if fw.busy("w-1", "p1") != want {
			t.Fatalf("%s: busy = %v", when, !want)
		}
	}
	busy(false, "idle")
	g := newGate(r)
	r.give(t, front.Task{Thread: "J2", New: true, Text: "a long job"})
	g.next(t)
	fw.ask("w-1", worker.Permission{ID: "p1", Tool: "Bash", Summary: "Bash: make deploy", Asked: r.clock.Now()})
	r.clock.Advance(time.Hour)
	busy(true, "the request waits in line")
	g.free <- struct{}{}
	g.next(t)
	busy(true, "the turn that asks")
	g.free <- struct{}{}
	r.quiet(t)
	busy(false, "the operator was asked")

	r.give(t, front.Task{Thread: "J2", Text: "another long job"})
	g.next(t)
	r.clock.Advance(time.Minute)
	r.give(t, front.Task{Thread: "J1", Text: "yes"})
	r.clock.Advance(time.Hour)
	r.sup.Tick()
	busy(true, "the answer waits in line")
	g.free <- struct{}{}
	g.next(t)
	g.free <- struct{}{}
	r.quiet(t)
	if allow != "Allowed once." || len(fw.decided) != 1 {
		t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
	}
	_ = r.sup.Close()
	busy(false, "closed")
}

// TestQueuePermissionOther: an answer to the question about one request does
// not allow another that was asked for while the question was open.
func TestQueuePermissionOther(t *testing.T) {
	for _, tc := range []struct {
		name string
		read bool // the second request's wake is read before the answer comes
	}{{"in line", false}, {"read", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fw := newFakeWorkers()
			r := newRig(t, Config{Workers: fw, ParallelTurns: 1})
			decide := func(call func(string, string, map[string]any) string, p string) string {
				return call("brain", "decide_permission", map[string]any{"worker": "w-1", "permission": p, "allow": true})
			}
			ask := map[string]any{"question": "Go ahead?", "urgency": "high"}
			var other, again string
			r.on("deploy the site", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
				switch {
				case n == 1:
					call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
					call("brain", "note", map[string]any{"kind": "tell", "text": "On it."})
				case strings.Contains(text, "yes, the first"):
					other = decide(call, "p2")
					call("brain", "ask", ask)
				case strings.Contains(text, "yes, the second"):
					again = decide(call, "p2")
				case strings.Contains(text, "request p1"):
					call("brain", "ask", ask)
				default: // told of p2 with the question about p1 open
					if out := call("brain", "ask", ask); !strings.HasPrefix(out, "ERROR") {
						t.Errorf("a second question = %s", out)
					}
				}
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
			fw.ask("w-1", worker.Permission{ID: "p1", Tool: "Bash", Summary: "Bash: make deploy", Asked: r.clock.Now()})
			r.quiet(t)
			r.clock.Advance(time.Second)
			hold := func() {}
			if !tc.read {
				g := newGate(r)
				r.give(t, front.Task{Thread: "J2", New: true, Text: "a long job"})
				g.next(t)
				hold = func() { close(g.free) }
			}
			fw.ask("w-1", worker.Permission{ID: "p2", Tool: "Bash", Summary: "Bash: rm -r old", Asked: r.clock.Now()})
			if tc.read {
				r.quiet(t)
			}
			r.clock.Advance(time.Second)
			r.give(t, front.Task{Thread: "J1", Text: "yes, the first"})
			hold()
			r.quiet(t)
			if !strings.Contains(other, "needs the operator's answer") || len(fw.decided) != 0 {
				t.Fatalf("the other request = %q, decided = %v", other, fw.decided)
			}
			r.clock.Advance(time.Second)
			r.task(t, front.Task{Thread: "J1", Text: "yes, the second"})
			if again != "Allowed once." {
				t.Fatalf("asked about it = %q", again)
			}
		})
	}
}

// TestQueueRescueRestart: a job whose rescue waited in line, or whose advice
// was cut, when wisp stopped still tells the operator that it has no result.
func TestQueueRescueRestart(t *testing.T) {
	for _, cut := range []bool{false, true} {
		t.Run(fmt.Sprintf("advice cut %v", cut), func(t *testing.T) {
			st := &memStore{m: map[string]SessionView{}}
			r := newRig(t, Config{Store: st, ParallelTurns: 1})
			if cut { // the second start is the advisor's
				advising := make(chan struct{})
				r.eng.onStart = func(n int) {
					if n == 2 {
						close(advising)
						<-r.sup.ctx.Done()
					}
				}
				r.give(t, front.Task{Thread: "J1", New: true, Text: "what is the weather"})
				<-advising
			} else {
				g := newGate(r)
				r.give(t, front.Task{Thread: "J1", New: true, Text: "what is the weather"})
				g.next(t)
				r.give(t, front.Task{Thread: "J2", New: true, Text: "a long one"})
				g.free <- struct{}{}
				if th := g.next(t); th != "J2" {
					t.Fatalf("%s runs, want J2", th)
				}
			}
			if err := r.sup.Close(); err != nil {
				t.Fatal(err)
			}
			if v := st.get("J1"); !v.Owed || len(v.Pending) != 1 || v.Pending[0].Origin != OriginRescue {
				t.Fatalf("saved = %+v", v)
			}
			again := newRig(t, Config{Store: st, ParallelTurns: 1})
			again.quiet(t)
			if !slices.ContainsFunc(again.Notes(), func(n front.Note) bool {
				return n.Thread == "J1" && strings.Contains(n.Text, "stopped without a result")
			}) {
				t.Fatalf("notes = %+v", again.Notes())
			}
		})
	}
}

// TestWorkersFull: a refused worker says how many run, the limit and what the
// session can do.
func TestWorkersFull(t *testing.T) {
	fw := newFakeWorkers()
	fw.max = 1
	r := newRig(t, Config{Workers: fw})
	out := map[string]string{}
	r.on("build", func(_ *testing.T, _ int, text string, call func(string, string, map[string]any) string) {
		if strings.Contains(text, "build one") {
			call("brain", "start_worker", map[string]any{"goal": "one"})
			out["mine"] = call("brain", "start_worker", map[string]any{"goal": "two"})
			return
		}
		out["other"] = call("brain", "start_worker", map[string]any{"goal": "three"})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "build one"})
	r.task(t, front.Task{Thread: "J2", New: true, Text: "build two"})
	for who, words := range map[string][]string{
		"mine":  {"ERROR", "1 run now", "at most 1", "w-1", "Wait", "worker_stop", "yourself"},
		"other": {"ERROR", "1 run now", "at most 1", "wake_at", "yourself"},
	} {
		for _, w := range words {
			if !strings.Contains(out[who], w) {
				t.Errorf("%s: %q lacks %q", who, out[who], w)
			}
		}
	}
}

// TestQueueStress: with events, messages, timers, failing starts and batches
// at once, the limit holds, every wake is given and nothing hangs.
func TestQueueStress(t *testing.T) {
	const limit, jobs, rounds = 3, 25, 12
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st, ParallelTurns: limit})
	var mu sync.Mutex
	running, most := 0, 0
	r.eng.block = func(context.Context, string) {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(200 * time.Microsecond)
		mu.Lock()
		running--
		mu.Unlock()
	}
	r.on("job", func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "subscribe", map[string]any{"subject": "evt.tick", "repeat": true, "note": "go on"})
			call("brain", "wake_at", map[string]any{"in_minutes": 1, "note": "timer"})
		}
	})
	for i := range jobs {
		r.give(t, front.Task{Thread: fmt.Sprint("J", i), New: true, Text: "job"})
	}
	r.quiet(t)
	var wg sync.WaitGroup
	for i := range jobs {
		wg.Go(func() {
			for n := range rounds {
				if err := r.sup.Task(front.Task{Thread: fmt.Sprint("J", i), Text: fmt.Sprintf("[%d.%d]", i, n)}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Go(func() {
		for range rounds {
			r.sup.Batch(func() {
				r.sup.OnEvent(Event{Subject: "evt.tick", At: r.clock.Now()})
				r.sup.OnEvent(Event{Subject: "evt.tick", At: r.clock.Now()})
			})
			r.clock.Advance(10 * time.Second)
			r.sup.Tick()
			_ = r.sup.Sessions()
		}
	})
	wg.Wait()
	r.quiet(t)
	if most > limit {
		t.Errorf("%d turns at once, the limit is %d", most, limit)
	}
	for i := range jobs {
		all := strings.Join(r.envelopes(fmt.Sprint("J", i)), "")
		for n := range rounds {
			if c := strings.Count(all, fmt.Sprintf("[%d.%d]</wake>", i, n)); c != 1 {
				t.Errorf("message %d.%d was given %d times", i, n, c)
			}
		}
	}
	if s := r.sup.Sessions(); slices.ContainsFunc(s, func(v SessionView) bool { return v.State != StateIdle || len(v.Pending) > 0 }) {
		t.Errorf("sessions = %+v", s)
	}
}

// TestQueueStressClose: closing while turns run and wait keeps every wake that
// no turn finished with.
func TestQueueStressClose(t *testing.T) {
	for range 20 {
		st := &memStore{m: map[string]SessionView{}}
		r := newRig(t, Config{Store: st, ParallelTurns: 2})
		r.eng.block = func(ctx context.Context, _ string) {
			select {
			case <-ctx.Done():
			case <-time.After(time.Millisecond):
			}
		}
		const jobs = 12
		for i := range jobs {
			r.give(t, front.Task{Thread: fmt.Sprint("J", i), New: true, Text: fmt.Sprintf("job [%d]", i)})
		}
		time.Sleep(2 * time.Millisecond)
		if err := r.sup.Close(); err != nil {
			t.Fatal(err)
		}
		for i := range jobs {
			th := fmt.Sprint("J", i)
			if v := st.get(th); len(v.Pending) == 0 && len(r.envelopes(th)) == 0 {
				t.Fatalf("%s was lost: %+v", th, v)
			}
		}
		saved := map[string]SessionView{}
		for i := range jobs {
			saved[fmt.Sprint("J", i)] = st.get(fmt.Sprint("J", i))
		}
		again := newRig(t, Config{Store: st, ParallelTurns: 2})
		again.quiet(t)
		for range jobs { // sessions without the operator's words come one at a time
			again.advance(t, retrySpacing)
		}
		for i := range jobs {
			th := fmt.Sprint("J", i)
			v := saved[th]
			if len(v.Pending) == 0 {
				continue
			}
			want := fmt.Sprintf("job [%d]</wake>", i)
			if !slices.ContainsFunc(v.Pending, func(w Wake) bool { return w.Origin == OriginFront }) {
				want = `<wake origin="rescue"` // its turn ended before the close and had the words
			}
			if !strings.Contains(strings.Join(again.envelopes(th), ""), want) {
				t.Fatalf("%s did not run again: %+v", th, v)
			}
		}
	}
}
