package brain

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestSavedBeforeItsTurn: the item that a turn began says that the brain has the
// turn's wakes, so that nothing gives them again after a restart. A kill can come
// right after it: the session is saved with them by then, for a new job and for
// an old one.
func TestSavedBeforeItsTurn(t *testing.T) {
	st := &hookStore{memStore: memStore{m: map[string]SessionView{}}}
	r := newRig(t, Config{Store: st})
	for _, tk := range []front.Task{{New: true, Thread: "J1", Text: "one"}, {Thread: "J1", Text: "two"}} {
		before := len(r.of("brain.turn"))
		saving, let := make(chan struct{}, 100), make(chan struct{})
		hook := func() { saving <- struct{}{}; <-let }
		st.onSave.Store(&hook)
		if err := r.sup.Task(tk); err != nil {
			t.Fatal(err)
		}
		<-saving
		time.Sleep(50 * time.Millisecond)
		if n := len(r.of("brain.turn")); n != before {
			t.Errorf("%q: %d turns began before the session was saved", tk.Text, n-before)
		}
		none := func() {}
		st.onSave.Store(&none)
		close(let)
		r.quiet(t)
		if n := len(r.of("brain.turn")); n == before {
			t.Errorf("%q had no turn", tk.Text)
		}
		vs, err := st.Load(context.Background())
		if err != nil || len(vs) != 1 {
			t.Fatalf("saved %+v, %v", vs, err)
		}
	}
}

// stuckStore is a store whose saves wait for their error from let, or for their
// context. Once let is closed they work.
type stuckStore struct {
	memStore
	saves atomic.Int32
	let   chan error
}

func (s *stuckStore) Save(ctx context.Context, vs []SessionView) error {
	s.saves.Add(1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-s.let:
		if err != nil {
			return err
		}
		return s.memStore.Save(ctx, vs)
	}
}

// begin gives a supervisor n jobs whose turns wait for their save.
func (s *stuckStore) begin(t *testing.T, n int) *rig {
	t.Helper()
	r := newRig(t, Config{Store: s})
	for i := range n {
		if err := r.sup.Task(front.Task{New: true, Thread: fmt.Sprintf("J%d", i), Text: "do it"}); err != nil {
			t.Fatal(err)
		}
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		r.eng.mu.Lock()
		started := len(r.eng.starts)
		r.eng.mu.Unlock()
		if started == n && s.saves.Load() > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d of %d jobs started", started, n)
		}
	}
	time.Sleep(20 * time.Millisecond)
	return r
}

// TestCloseWithStuckSaves: with a database that takes no write, Close waits for a
// few saves, not for one of each job that begins.
func TestCloseWithStuckSaves(t *testing.T) {
	const jobs = 16
	st := &stuckStore{memStore: memStore{m: map[string]SessionView{}}, let: make(chan error)}
	r := st.begin(t, jobs)
	closed := make(chan struct{})
	go func() { defer close(closed); _ = r.sup.Close() }()
	<-r.sup.ctx.Done()
	waits := 0
	for {
		time.Sleep(50 * time.Millisecond) // the limit of a save
		select {
		case st.let <- context.DeadlineExceeded: // a save that nothing cut
			waits++
			continue
		case <-closed:
		}
		break
	}
	if waits > 5 {
		t.Errorf("Close waited for %d saves with %d jobs", waits, jobs)
	}
}

// TestCutBeforeItsTurn: Close cuts the save before a job's turn. No model gets
// the turn and no item says that it began, and the next start runs it once.
func TestCutBeforeItsTurn(t *testing.T) {
	st := &stuckStore{memStore: memStore{m: map[string]SessionView{}}, let: make(chan error)}
	r := st.begin(t, 1)
	context.AfterFunc(r.sup.ctx, func() { close(st.let) })
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	if n, items := len(r.eng.turns["J0"]), len(r.of("brain.turn")); n != 0 || items != 0 {
		t.Fatalf("%d turns, %d items of one", n, items)
	}
	given := 0
	for range 2 { // the second start finds it done
		r = newRig(t, Config{Store: st})
		r.quiet(t)
		if err := r.sup.Close(); err != nil {
			t.Fatal(err)
		}
		given += strings.Count(strings.Join(r.eng.turns["J0"], ""), ">do it</wake>")
	}
	if given != 1 {
		t.Errorf("the job was given %d times after the start", given)
	}
}
