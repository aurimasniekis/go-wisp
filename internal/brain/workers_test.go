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

// fakeWorkers is an in-memory Workers.
type fakeWorkers struct {
	mu      sync.Mutex
	n       int
	ws      map[string]*worker.Info
	fn      func(worker.Event)
	sent    []string
	decided []string
	stopped []string
	files   []worker.File
	dir     string                               // each worker's directory, when set
	max     int                                  // how many may be started, when set
	busy    func(worker, permission string) bool // the last start's Spec.Busy
	// stopping runs as a worker is being stopped, before it has ended.
	stopping func(worker.Info)
}

func newFakeWorkers() *fakeWorkers { return &fakeWorkers{ws: map[string]*worker.Info{}} }

func (f *fakeWorkers) Start(_ context.Context, spec worker.Spec) (worker.Info, error) {
	f.mu.Lock()
	if f.max > 0 && f.n >= f.max {
		defer f.mu.Unlock()
		return worker.Info{}, &worker.FullError{Running: f.n, Max: f.max}
	}
	f.n++
	in := &worker.Info{ID: fmt.Sprintf("w-%d", f.n), Operator: spec.Operator, Thread: spec.Thread, Goal: spec.Goal, Phase: worker.PhaseStarting, Dir: f.dir}
	f.files = append(f.files, spec.Files...)
	f.busy = spec.Busy
	f.ws[in.ID] = in
	fn := f.fn
	f.mu.Unlock()
	fn(worker.Event{Kind: worker.EventStarted, Worker: *in})
	return *in, nil
}

func (f *fakeWorkers) Get(id string) (worker.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in, ok := f.ws[id]
	if !ok {
		return worker.Info{}, worker.ErrNotFound
	}
	return *in, nil
}

func (f *fakeWorkers) Screen(_ context.Context, id string, _ int) (string, error) {
	return "screen of " + id + ": all tests pass", nil
}

func (f *fakeWorkers) Send(_ context.Context, id, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, id+": "+text)
	return nil
}

func (f *fakeWorkers) Decide(id, perm string, allow, always bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decided = append(f.decided, fmt.Sprintf("%s/%s allow=%v always=%v", id, perm, allow, always))
	f.ws[id].Pending = slices.DeleteFunc(f.ws[id].Pending, func(p worker.Permission) bool { return p.ID == perm })
	return nil
}

func (f *fakeWorkers) Stop(_ context.Context, id string) (worker.Info, error) {
	f.mu.Lock()
	in := f.ws[id]
	if f.stopping != nil && in.Ended == nil {
		cp := *in
		f.mu.Unlock()
		f.stopping(cp)
		f.mu.Lock()
	}
	if in.Ended != nil {
		f.mu.Unlock()
		return *in, worker.ErrFinished
	}
	now := time.Now()
	in.Ended, in.Reason, in.Phase = &now, "stopped", worker.PhaseFinished
	f.stopped = append(f.stopped, id)
	cp, fn := *in, f.fn
	f.mu.Unlock()
	fn(worker.Event{Kind: worker.EventFinished, Worker: cp})
	return cp, nil
}

func (f *fakeWorkers) Listen(_ string, fn func(worker.Event)) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fn = fn
	return func() {}
}

// ask is a worker asking a permission.
func (f *fakeWorkers) ask(id string, p worker.Permission) {
	f.mu.Lock()
	f.ws[id].Pending = append(f.ws[id].Pending, p)
	ev, fn := worker.Event{Kind: worker.EventPermission, Worker: *f.ws[id], Permission: &p}, f.fn
	f.mu.Unlock()
	fn(ev)
}

func (f *fakeWorkers) event(kind, id string, mod func(*worker.Info)) worker.Event {
	f.mu.Lock()
	in := f.ws[id]
	if mod != nil {
		mod(in)
	}
	ev := worker.Event{Kind: kind, Worker: *in}
	fn := f.fn
	f.mu.Unlock()
	fn(ev)
	return ev
}

func TestWorkerTurnWakesTheSession(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	r.on("fix the flaky test", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if n > 1 {
			afterTurn(t, text, call)
			return
		}
		if out := call("brain", "start_worker", map[string]any{"goal": "Fix the flaky test in the store package."}); !strings.Contains(out, `"worker":"w-1"`) {
			t.Errorf("start_worker = %s", out)
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "fix the flaky test"})
	s := r.session(t, "J1")
	if s.State != StateIdle || len(s.Workers) != 1 || s.Workers[0] != "w-1" {
		t.Fatalf("a session with a live worker must stay open: %+v", s)
	}
	if it := r.of("brain.worker"); len(it) != 1 || data(t, it[0])["event"] != "started" || it[0].Thread != "J1" {
		t.Fatalf("worker items = %+v", it)
	}

	fw.event(worker.EventTurn, "w-1", func(in *worker.Info) { in.Turn, in.Phase = 1, worker.PhaseIdle })
	r.quiet(t)
	s = r.session(t, "J1")
	if s.State != StateDone || len(s.Workers) != 0 {
		t.Fatalf("session = %+v", s)
	}
	if len(fw.stopped) != 1 {
		t.Fatalf("stopped = %v", fw.stopped)
	}
	var wake map[string]any
	for _, it := range r.of("brain.wake") {
		if w := data(t, it); w["origin"] == OriginWorker {
			wake = w
		}
	}
	if wake == nil || wake["ref"] != "w-1" || !strings.Contains(wake["text"].(string), "ended turn 1") {
		t.Fatalf("wake = %v", wake)
	}
}

// A worker's items name what it still waits for, oldest first, and one that
// works again wakes nobody.
func TestWorkerItemsPending(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	r.on("deploy the site", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
	pending := func(ids ...string) {
		fw.mu.Lock()
		defer fw.mu.Unlock()
		fw.ws["w-1"].Pending = nil
		for _, id := range ids {
			fw.ws["w-1"].Pending = append(fw.ws["w-1"].Pending, worker.Permission{ID: id, Summary: "Bash: " + id})
		}
	}
	last := func() (ids []string) {
		items := r.of("brain.worker")
		list, _ := data(t, items[len(items)-1])["pending"].([]any)
		for _, p := range list {
			ids = append(ids, p.(map[string]any)["summary"].(string))
		}
		return ids
	}
	pending("ls", "rm")
	fw.event(worker.EventDecided, "w-1", nil)
	if got := last(); !slices.Equal(got, []string{"Bash: ls", "Bash: rm"}) {
		t.Errorf("pending = %q", got)
	}
	pending()
	fw.event(worker.EventWorking, "w-1", nil)
	r.quiet(t)
	if got := last(); got != nil || data(t, r.of("brain.worker")[len(r.of("brain.worker"))-1])["event"] != "working" {
		t.Errorf("pending = %q", got)
	}
}

func afterTurn(t *testing.T, text string, call func(string, string, map[string]any) string) {
	{
		if !strings.Contains(text, "<workers>w-1</workers>") {
			t.Errorf("envelope lacks the worker: %s", text)
		}
		if out := call("brain", "worker_read", map[string]any{"worker": "w-1"}); !strings.Contains(out, "all tests pass") {
			t.Errorf("worker_read = %s", out)
		}
		call("brain", "worker_stop", map[string]any{"worker": "w-1"})
		call("brain", "note", map[string]any{"kind": "tell", "text": "The flaky test is fixed."})
		call("brain", "finish", map[string]any{"summary": "fixed"})
	}
}

func TestWorkerPermissionNeedsTheOperator(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	r.on("deploy the site", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		switch n {
		case 1:
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		case 2:
			permissionTurn(t, text, call)
		case 3:
			if out := call("brain", "decide_permission", map[string]any{"worker": "w-1", "permission": "p1", "allow": true, "always": true}); strings.HasPrefix(out, "ERROR") {
				t.Errorf("allow = %s", out)
			}
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "deploy the site"})
	perm := &worker.Permission{ID: "p1", Tool: "Bash", Summary: "Bash: make deploy", Asked: r.clock.Now()}
	fw.mu.Lock()
	fw.ws["w-1"].Pending = []worker.Permission{*perm}
	fw.mu.Unlock()
	ev := worker.Event{Kind: worker.EventPermission, Worker: *fw.ws["w-1"], Permission: perm}
	fw.fn(ev)
	r.quiet(t)
	if n := r.Notes(); len(n) != 1 || n[0].Kind != front.NoteAsk || n[0].Urgency != UrgencyHigh || n[0].Default != "" {
		t.Fatalf("notes = %+v", n)
	}
	r.clock.Advance(time.Minute)
	r.task(t, said(r, "yes, and it may keep deploying"))
	if len(fw.decided) != 1 || fw.decided[0] != "w-1/p1 allow=true always=true" {
		t.Fatalf("decided = %v", fw.decided)
	}
}

func permissionTurn(t *testing.T, text string, call func(string, string, map[string]any) string) {
	{
		if !strings.Contains(text, "request p1") || !strings.Contains(text, "Bash: make deploy") {
			t.Errorf("envelope: %s", text)
		}
		// Allowing before the operator answered is refused.
		if out := call("brain", "decide_permission", map[string]any{"worker": "w-1", "permission": "p1", "allow": true}); !strings.HasPrefix(out, "ERROR") {
			t.Errorf("early allow = %s", out)
		}
		if !strings.Contains(text, `permissions ["w-1/p1"]`) {
			t.Errorf("the wake does not say how to ask: %s", text)
		}
		if out := call("brain", "ask", map[string]any{"question": "May it?", "always": true}); !strings.HasPrefix(out, "ERROR") {
			t.Errorf("always without a request = %s", out)
		}
		call("brain", "ask", map[string]any{"question": "The worker wants to deploy the site, now and whenever it needs to in this job. Go ahead?", "urgency": "high",
			"permissions": []string{"w-1/p1"}, "always": true})
	}
}

func TestWorkerToolsStayInTheirSession(t *testing.T) {
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw})
	r.on("job one", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "start_worker", map[string]any{"goal": "one"})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "job one"})
	r.on("job two", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		for _, tool := range []string{"worker_read", "worker_status", "worker_stop"} {
			if out := call("brain", tool, map[string]any{"worker": "w-1"}); !strings.HasPrefix(out, "ERROR") {
				t.Errorf("%s on another session's worker = %s", tool, out)
			}
		}
		call("brain", "finish", map[string]any{"summary": "x"})
	})
	r.task(t, front.Task{Thread: "J2", New: true, Text: "job two"})
	if len(fw.stopped) != 0 {
		t.Fatalf("stopped = %v", fw.stopped)
	}
}
