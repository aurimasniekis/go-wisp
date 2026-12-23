package brain

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-x/clock"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// memStore is a Store in memory.
type memStore struct {
	mu sync.Mutex
	m  map[string]SessionView
}

func (m *memStore) Load(context.Context) ([]SessionView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vs := slices.Collect(maps.Values(m.m))
	slices.SortFunc(vs, func(a, b SessionView) int {
		return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.Thread, b.Thread))
	})
	return vs, nil
}

func (m *memStore) Save(_ context.Context, vs []SessionView) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range vs {
		// Only what the real store keeps.
		js, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var kept SessionView
		if err := json.Unmarshal(js, &kept); err != nil {
			return err
		}
		m.m[v.Thread] = kept
	}
	return nil
}

func (m *memStore) get(thread string) SessionView {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.m[thread]
}

// TestRestore restarts a supervisor: the new one has the session's holds,
// question and conversation, and resumes it at the next wake.
func TestRestore(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	r.on("watch the backups", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "subscribe", map[string]any{"subject": "evt.backup.*.failed", "repeat": true, "note": "tell if one fails"})
			call("brain", "wake_at", map[string]any{"in_minutes": 120, "note": "check the last run"})
			call("brain", "ask", map[string]any{"question": "Every host?", "default": "yes"})
		}
	})
	r.task(t, front.Task{New: true, Thread: "th-1", Text: "watch the backups"})
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	saved := st.get("th-1")
	if saved.State != StateWaiting || len(saved.Subs) != 1 || len(saved.Timers) != 1 || saved.Question == nil || saved.ClaudeID != "claude-th-1" {
		t.Fatalf("saved: %+v", saved)
	}

	r2 := newRig(t, Config{Store: st})
	got := r2.session(t, "th-1")
	if got.State != StateWaiting || got.Purpose != "watch the backups" || len(got.Subs) != 1 || got.Turns != 1 || got.Question.Text != "Every host?" {
		t.Fatalf("restored: %+v", got)
	}
	if len(r2.of("brain.restored")) != 1 {
		t.Error("no brain.restored item")
	}
	// The answer resumes the conversation, and the subscription still routes.
	r2.task(t, front.Task{Thread: "th-1", Text: "yes, all"})
	r2.sup.OnEvent(Event{Subject: "evt.backup.nas.failed", At: r2.clock.Now()})
	r2.quiet(t)
	r2.eng.mu.Lock()
	starts, turns := slices.Clone(r2.eng.starts), len(r2.eng.turns["th-1"])
	r2.eng.mu.Unlock()
	if len(starts) == 0 || starts[0].Resume != "claude-th-1" {
		t.Errorf("not resumed: %+v", starts)
	}
	if turns != 2 {
		t.Errorf("%d turns after the restart, want 2 (the answer, the event)", turns)
	}
	// The timer fires on the new supervisor's clock.
	r2.advance(t, 2*time.Hour)
	r2.eng.mu.Lock()
	last := r2.eng.turns["th-1"][len(r2.eng.turns["th-1"])-1]
	r2.eng.mu.Unlock()
	if !strings.Contains(last, "check the last run") {
		t.Errorf("the timer did not fire after the restart: %s", last)
	}
}

// TestRestoreInterrupted: a turn cut by shutting down wakes the session
// after the restart to check what was done.
func TestRestoreInterrupted(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	started := make(chan struct{})
	r.on("slow job", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "later"})
			close(started)
		}
	})
	r.eng.block = func(ctx context.Context, thread string) {
		if thread == "th-2" {
			<-ctx.Done()
		}
	}
	if err := r.sup.Task(front.Task{New: true, Thread: "th-2", Text: "slow job"}); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	if v := st.get("th-2"); !v.Interrupted || v.State != StateIdle {
		t.Fatalf("saved: %+v", v)
	}
	r2 := newRig(t, Config{Store: st})
	r2.quiet(t)
	r2.eng.mu.Lock()
	turns := slices.Clone(r2.eng.turns["th-2"])
	r2.eng.mu.Unlock()
	// Given again, so not rescued as well.
	if len(turns) != 1 || !strings.Contains(turns[0], "cut short") || !strings.Contains(turns[0], `origin="restart"`) ||
		strings.Contains(turns[0], `origin="rescue"`) {
		t.Fatalf("restart wake: %q", turns)
	}
	if r2.session(t, "th-2").Interrupted {
		t.Error("still interrupted after a turn")
	}
}

// TestRestoreStuckTurn: a turn that outlives Close's wait is saved as cut,
// with its wake, and after the restart the session gets the task again,
// with what it came with, besides the notice.
func TestRestoreStuckTurn(t *testing.T) {
	old := restartWait
	restartWait = 50 * time.Millisecond
	t.Cleanup(func() { restartWait = old })
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	release, started := make(chan struct{}), make(chan struct{})
	r.on("reviewer", func(*testing.T, int, string, func(string, string, map[string]any) string) {})
	var once sync.Once
	r.eng.block = func(_ context.Context, thread string) {
		if thread == "th-3" {
			once.Do(func() {
				close(started)
				<-release // ignores the cancel, like a container slow to stop
			})
		}
	}
	t.Cleanup(func() { close(release) })
	if err := r.sup.Task(front.Task{New: true, Thread: "th-3", Text: "what is the reviewer working on", Re: "tg-5"}); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	v := st.get("th-3")
	if !v.Interrupted || len(v.Pending) != 1 || v.Pending[0].Text != "what is the reviewer working on" {
		t.Fatalf("saved: %+v", v)
	}
	r2 := newRig(t, Config{Store: st})
	r2.on("reviewer", func(_ *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "It works on PR 12."})
	})
	r2.quiet(t)
	r2.eng.mu.Lock()
	turns := slices.Clone(r2.eng.turns["th-3"])
	r2.eng.mu.Unlock()
	if len(turns) != 1 || !strings.Contains(turns[0], "cut short") || !strings.Contains(turns[0], "what is the reviewer working on") {
		t.Fatalf("after the restart: %q", turns)
	}
	again := r2.of("brain.wake")
	if len(again) != 2 {
		t.Fatalf("wakes: %+v", again)
	}
	if w, _ := again[1].Data.(Wake); w.Origin != OriginFront || w.Data["re"] != "tg-5" || w.Data["again"] == nil || w.ID == v.Pending[0].ID {
		t.Errorf("the task again: %+v", again[1].Data)
	}
	if s := r2.session(t, "th-3"); s.Interrupted || len(s.Pending) != 0 {
		t.Errorf("after its turn: %+v", s)
	}
}

// TestMessageWhileClosing: messages that arrive while Close runs are saved
// with what already waited, and each is given once after the restart, to a
// session whose turn was cut as to an idle one.
func TestMessageWhileClosing(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st, KeepWarm: true})
	r.on("idle job", func(_ *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "later"})
	})
	r.task(t, front.Task{New: true, Thread: "th-idle", Text: "idle job"})
	started := make(chan struct{})
	r.eng.block = func(ctx context.Context, thread string) {
		if thread == "th-cut" {
			close(started)
			<-ctx.Done()
		}
	}
	if err := r.sup.Task(front.Task{New: true, Thread: "th-cut", Text: "slow job"}); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := r.sup.Task(front.Task{Thread: "th-cut", Text: "sent before closing"}); err != nil {
		t.Fatal(err)
	}
	// Close closes the idle conversation after it has cancelled the turns and
	// before it saves: the moment the messages arrive.
	r.eng.onClose = func(thread string) {
		if thread != "th-idle" {
			return
		}
		r.quiet(t) // the cut turn has wound down
		for _, tk := range []front.Task{{Thread: "th-cut", Text: "sent to the cut session"}, {Thread: "th-idle", Text: "sent to the idle session"}} {
			if err := r.sup.Task(tk); err != nil {
				t.Error(err)
			}
		}
		if err := r.sup.Wake(Wake{Thread: "th-cut", Text: "delivered by the API"}); err != nil {
			t.Error(err)
		}
	}
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"th-cut":  {"slow job", "sent before closing", "sent to the cut session", "delivered by the API"},
		"th-idle": {"sent to the idle session"},
	}
	for thread, texts := range want {
		var saved []string
		for _, w := range st.get(thread).Pending {
			saved = append(saved, w.Text)
		}
		if !slices.Equal(saved, texts) {
			t.Errorf("%s saved %q, want %q", thread, saved, texts)
		}
	}

	r2 := newRig(t, Config{Store: st})
	r2.on("job", func(_ *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Done."}) // else the session is rescued
	})
	r2.quiet(t)
	r2.advance(t, retrySpacing) // the second session's turn may be spaced out
	r2.eng.mu.Lock()
	defer r2.eng.mu.Unlock()
	for thread, texts := range want {
		turns := r2.eng.turns[thread]
		if len(turns) != 1 {
			t.Errorf("%s: %d turns after the restart, want 1: %q", thread, len(turns), turns)
			continue
		}
		// Only the wakes: a session's purpose is its first task's text.
		_, wakes, _ := strings.Cut(turns[0], "<wakes>")
		for _, text := range texts {
			if n := strings.Count(wakes, ">"+text); n != 1 {
				t.Errorf("%s: %q given %d times: %s", thread, text, n, turns[0])
			}
		}
	}
}

// hookStore runs onSave before each save.
type hookStore struct {
	memStore
	onSave atomic.Pointer[func()]
}

func (h *hookStore) Save(ctx context.Context, vs []SessionView) error {
	if f := h.onSave.Load(); f != nil {
		(*f)()
	}
	return h.memStore.Save(ctx, vs)
}

// TestMessageAfterLastSave: once Close has taken what it saves last, a task
// or wake is refused, so its sender knows it was not taken.
func TestMessageAfterLastSave(t *testing.T) {
	st := &hookStore{memStore: memStore{m: map[string]SessionView{}}}
	r := newRig(t, Config{Store: st})
	r.task(t, front.Task{New: true, Thread: "th-1", Text: "job"})
	send := func(when string) {
		for name, err := range map[string]error{
			"task":         r.sup.Task(front.Task{Thread: "th-1", Text: "late"}),
			"new task":     r.sup.Task(front.Task{New: true, Thread: "th-new-" + when, Text: "late"}),
			"thread wake":  r.sup.Wake(Wake{Thread: "th-1", Text: "late"}),
			"subject wake": r.sup.Wake(Wake{Subject: "evt.late", Text: "late"}),
		} {
			if !errors.Is(err, ErrClosing) {
				t.Errorf("%s %s the last save: %v, want ErrClosing", name, when, err)
			}
		}
	}
	during := false
	hook := func() {
		r.sup.mu.Lock()
		last := r.sup.sealed
		r.sup.mu.Unlock()
		if last {
			during = true
			send("during")
		}
	}
	st.onSave.Store(&hook) // the saver is already running
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	if !during {
		t.Fatal("no last save")
	}
	send("after")
	if got := r.sup.Sessions(); len(got) != 1 || len(got[0].Pending) != 0 {
		t.Errorf("sessions after the refusals: %+v", got)
	}
}

// TestRestoreActive: a session saved mid-turn (wisp was killed) counts as
// cut.
func TestRestoreActive(t *testing.T) {
	st := &memStore{m: map[string]SessionView{"th-4": {Thread: "th-4", Purpose: "p", Origin: OriginFront, State: StateActive,
		Started: time.Now(), ClaudeID: "c-4"}}}
	r := newRig(t, Config{Store: st})
	r.quiet(t)
	r.eng.mu.Lock()
	turns := slices.Clone(r.eng.turns["th-4"])
	r.eng.mu.Unlock()
	if len(turns) != 1 || !strings.Contains(turns[0], "cut short") {
		t.Fatalf("after the restart: %q", turns)
	}
}

// TestSavedDone: a session that finished is saved done, without waiting
// for Close, so a restart doesn't take its last turn for a cut one.
func TestSavedDone(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	r.eng.closeDelay = 200 * time.Millisecond // the save after finish runs first
	r.on("look up the menu", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "finish", map[string]any{"summary": "sent"})
	})
	r.task(t, front.Task{New: true, Thread: "th-d", Text: "look up the menu"})
	deadline := time.Now().Add(5 * time.Second)
	for st.get("th-d").State != StateDone {
		if time.Now().After(deadline) {
			t.Fatalf("saved state %q, want done", st.get("th-d").State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestNoteContent: a note's content reaches the Front as it was given.
func TestNoteContent(t *testing.T) {
	r := newRig(t, Config{})
	r.on("get the menu", func(t *testing.T, n int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Today's lunch menu.", "content": " Cepelinai 7.90 "})
	})
	r.task(t, front.Task{New: true, Thread: "th-c", Text: "get the menu"})
	notes := r.Notes()
	if len(notes) != 1 || notes[0].Content != "Cepelinai 7.90" {
		t.Errorf("notes %+v", notes)
	}
}

// TestEventAfterLastSave: an event that comes after the last save changes
// nothing: nothing would save it, so a subscription must not be used up.
func TestEventAfterLastSave(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	r.on("watch the build", func(_ *testing.T, _ int, _ string, call func(string, string, map[string]any) string) {
		call("brain", "subscribe", map[string]any{"subject": "evt.build", "note": "tell"})
	})
	r.task(t, front.Task{Thread: "th-1", New: true, Text: "watch the build"})
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	r.sup.OnEvent(Event{Subject: "evt.build", At: t0})
	err := r.sup.Wake(Wake{Subject: "evt.build"})
	if !errors.Is(err, ErrClosing) || apperr.CodeOf(err) != apperr.CodeUnavailable {
		t.Errorf("wake after the last save: %v (%s)", err, apperr.CodeOf(err))
	}
	if got := r.sup.Sessions(); len(got) != 1 || len(got[0].Subs) != 1 || len(got[0].Pending) != 0 {
		t.Errorf("sessions after a late event: %+v", got)
	}
	// Only the refusal is ErrClosing, not whatever else is unavailable.
	if errors.Is(apperr.New(apperr.CodeUnavailable, "something else"), ErrClosing) {
		t.Error("another unavailable error matches ErrClosing")
	}
}

// slowListen registers a listener late, as a busy node does.
type slowListen struct{ *fakeWorkers }

func (s slowListen) Listen(operator string, fn func(worker.Event)) func() {
	time.Sleep(50 * time.Millisecond)
	return s.fakeWorkers.Listen(operator, fn)
}

// TestRestoreListensFirst: a turn that restoring starts has its workers' events
// heard.
func TestRestoreListensFirst(t *testing.T) {
	st := &memStore{m: map[string]SessionView{"J1": {Thread: "J1", Purpose: "deploy the site", State: StateActive}}}
	r := &rig{eng: &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}}
	r.on("deploy the site", func(_ *testing.T, _ int, _ string, call callFunc) {
		call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		call("brain", "note", map[string]any{"kind": "tell", "text": "On it."})
	})
	sup, err := New(Config{Operator: "op1", Clock: clock.NewFake(t0), Engine: r.eng, Store: st, Workers: slowListen{newFakeWorkers()}})
	if err != nil {
		t.Fatal(err)
	}
	r.sup = sup
	r.quiet(t)
	if s := r.session(t, "J1"); len(s.Workers) != 1 {
		t.Errorf("session = %+v", s)
	}
	if err := sup.Close(); err != nil {
		t.Fatal(err)
	}
}
