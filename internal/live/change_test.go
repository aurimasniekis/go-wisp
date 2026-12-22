package live_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// changing starts a setup change and returns while it is closing the old
// assistants, which lasts until release; done is closed when it has ended.
func changing(t *testing.T, w *newsroom) (release func(), done <-chan struct{}) {
	t.Helper()
	closing, held := make(chan struct{}, 8), make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release) // before the manager's, which waits for the change
	w.closing = func() {
		closing <- struct{}{}
		<-held
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.Changed(context.Background())
	}()
	got(t, "the old assistants to close", closing)
	return release, ended
}

// column returns a column of the items of type typ, in the order they were
// recorded.
func column(t *testing.T, w *newsroom, db *store.DB, field, typ string) []string {
	t.Helper()
	w.items.Flush()
	rows, err := db.Read().QueryContext(context.Background(),
		`SELECT json_extract(data, ?) FROM items WHERE type = ? AND COALESCE(json_extract(data, '$.kind'), 'reply') = 'reply' ORDER BY id`, "$."+field, typ)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMessageDuringSetupChange: what is said while a setup change closes the
// old assistants waits for the new ones and is answered once, in order.
func TestMessageDuringSetupChange(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	for _, c := range []struct {
		name string
		// atOnce says each is sent without waiting for the one before (the
		// web chat), not one by one (a gateway's inbox).
		atOnce bool
	}{
		{name: "one after another"},
		{name: "while the earlier ones wait", atOnce: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := startDB(t, "me")
			w := startNews(t, db, &post{}, quickTellers(), nil)
			release, changed := changing(t, w)
			var wg sync.WaitGroup
			say := func(id string) {
				msg := front.Msg{ID: id, Source: "telegram_chat", Text: "are you there?"}
				if _, err := w.Message(context.Background(), "me", msg); err != nil {
					t.Errorf("%s: %v", id, err)
				}
			}
			if c.atOnce {
				for _, id := range ids {
					wg.Go(func() { say(id) })
					time.Sleep(20 * time.Millisecond)
				}
			} else {
				wg.Go(func() {
					for _, id := range ids {
						say(id)
					}
				})
				time.Sleep(100 * time.Millisecond)
			}
			release()
			got(t, "the change", changed)
			within(t, "the messages", wg.Wait)
			if taken := column(t, w, db, "id", "operator.message"); !slices.Equal(taken, ids) {
				t.Errorf("taken %q, want %q", taken, ids)
			}
			if answered := column(t, w, db, "re", "front.block"); !slices.Equal(answered, ids) {
				t.Errorf("answered %q, want %q", answered, ids)
			}
		})
	}
}

// TestNoAssistantAtOnce: an operator without an assistant gets the error at
// once, also while a setup change is under way.
func TestNoAssistantAtOnce(t *testing.T) {
	db := startDB(t, "me")
	w := startNews(t, db, &post{}, quickTellers(), nil)
	refused := func() {
		t.Helper()
		within(t, "the refusal", func() {
			_, err := w.Message(context.Background(), "nobody", front.Msg{ID: "a", Source: "telegram_chat", Text: "hi"})
			if apperr.CodeOf(err) != apperr.CodeNotFound {
				t.Errorf("got %v", err)
			}
		})
	}
	refused()
	release, changed := changing(t, w)
	refused()
	release()
	got(t, "the change", changed)
	refused()
}

// TestStopWhileWaitingForSetupChange: a stop doesn't wait for a change under
// way on behalf of a message, which is left to be taken in.
func TestStopWhileWaitingForSetupChange(t *testing.T) {
	db := startDB(t, "me")
	w := startNews(t, db, &post{}, quickTellers(), nil)
	release, changed := changing(t, w)
	refused := make(chan error, 1)
	go func() {
		_, err := w.Message(context.Background(), "me", front.Msg{ID: "a", Source: "telegram_chat", Text: "hi"})
		refused <- err
	}()
	time.Sleep(100 * time.Millisecond) // it is waiting
	w.Interrupt()
	select {
	case err := <-refused:
		if apperr.CodeOf(err) != apperr.CodeUnavailable {
			t.Errorf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the message waits for the change")
	}
	release()
	got(t, "the change", changed)
}
