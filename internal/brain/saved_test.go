package brain

import (
	"context"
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
