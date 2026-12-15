package brain

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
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
	slices.SortFunc(vs, func(a, b SessionView) int { return a.Started.Compare(b.Started) })
	return vs, nil
}

func (m *memStore) Save(_ context.Context, vs []SessionView) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range vs {
		m.m[v.Thread] = v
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
	if len(turns) != 1 || !strings.Contains(turns[0], "cut short") || !strings.Contains(turns[0], `origin="restart"`) {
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
