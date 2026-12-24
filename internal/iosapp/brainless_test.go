package iosapp_test

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// TestTaskWithoutTheBrain: wisp is killed with the answer written and the task
// not yet with the brain, and starts again before Docker does. The app is
// answered meanwhile, and the task is given once when Docker is back, also when
// wisp stopped again before that, and when Docker stays away for longer than a
// start looks back.
func TestTaskWithoutTheBrain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		restarts int
		// long has the task's item leave what a start looks back at while
		// Docker is away.
		long bool
	}{
		"docker comes back":               {},
		"a stop before docker comes back": {restarts: 1},
		"docker is long away":             {long: true},
		"long away after a stop":          {restarts: 1, long: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			// A start looks back an hour.
			d, err := setup.Load(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			d.Conversations.Keep = time.Hour
			if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "killed.db")
			var once sync.Once
			w := run(t, db, &model{say: handOver}, options{at: func(step string) {
				if step == "answer written" {
					once.Do(func() {
						if err := db.Snapshot(context.Background(), path); err != nil {
							t.Error(err)
						}
					})
				}
			}})
			w.send(t, 1, "look it up", 0)
			w.settled(t)
			w.stop(t)

			db = openDB(t, path)
			const margin = 5 * time.Second
			leaves := time.Now().Add(margin)
			if tc.long {
				// An item's id begins with its time.
				change(t, db, "UPDATE items SET id = '"+trace.NewID(leaves.Add(-time.Hour))[:10]+
					"' || substr(id, 11) WHERE type = 'front.block' AND json_extract(data, '$.kind') = 'task'")
			}
			down := &atomic.Bool{}
			down.Store(true)
			b := &tellingBrain{}
			w = run(t, db, &model{say: echo}, options{down: down, brain: b})
			w.settled(t)
			w.send(t, 2, "hello", 0)
			w.settled(t)
			want := []string{"One.", "Two.", "Three.", "Re: hello"}
			if got := w.told(t); !slices.Equal(got, want) {
				t.Errorf("without the brain: told %q, want %q", got, want)
			}
			for _, r := range w.rows(t) {
				if r.From == applog.FromOperator && r.State != applog.StateDone {
					t.Errorf("without the brain: %q is %s", r.Text, r.State)
				}
			}
			for range tc.restarts {
				w.stop(t)
				w = run(t, db, &model{say: echo}, options{down: down, brain: b})
				w.send(t, 3, "again", 0)
				w.settled(t)
			}
			if tc.long {
				time.Sleep(time.Until(leaves) + 100*time.Millisecond)
			}
			down.Store(false)
			waitFor(t, "the task", func() bool { return b.turns("Look it up") > 0 })
			time.Sleep(200 * time.Millisecond) // nothing more may come
			if n := b.turns("Look it up"); n != 1 {
				t.Errorf("the task had %d turns", n)
			}
			if n := w.jobs(); n != 1 {
				t.Errorf("%d jobs", n)
			}
		})
	}
}

// TestTasksKeptWithoutTheBrain: what a look found is kept while the brain is
// away, and the items aren't read again for it every time: it is given although
// they are gone by then.
func TestTasksKeptWithoutTheBrain(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	var once sync.Once
	w := run(t, db, &model{say: handOver}, options{at: func(step string) {
		if step == "answer written" {
			once.Do(func() {
				if err := db.Snapshot(context.Background(), path); err != nil {
					t.Error(err)
				}
			})
		}
	}})
	w.send(t, 1, "look it up", 0)
	w.settled(t)
	w.stop(t)

	db = openDB(t, path)
	down := &atomic.Bool{}
	down.Store(true)
	b := &tellingBrain{}
	w = run(t, db, &model{say: echo}, options{down: down, brain: b})
	w.settled(t)
	w.send(t, 2, "hello", 0)
	w.settled(t) // the look for tasks comes before a message is done
	change(t, db, "DELETE FROM items WHERE type = 'front.block' AND json_extract(data, '$.kind') = 'task'")
	down.Store(false)
	waitFor(t, "the task", func() bool { return b.turns("Look it up") > 0 })
}

// TestKeptTaskWithoutItsRow: a task kept while the brain is away, whose message
// is pruned meanwhile, has nothing to be given, and doesn't hold up the messages
// that come after it.
func TestKeptTaskWithoutItsRow(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	var once sync.Once
	w := run(t, db, &model{say: handOver}, options{at: func(step string) {
		if step == "answer written" {
			once.Do(func() {
				if err := db.Snapshot(context.Background(), path); err != nil {
					t.Error(err)
				}
			})
		}
	}})
	w.send(t, 1, "look it up", 0)
	w.settled(t)
	w.stop(t)

	db = openDB(t, path)
	down := &atomic.Bool{}
	down.Store(true)
	b := &tellingBrain{}
	w = run(t, db, &model{say: echo}, options{down: down, brain: b})
	w.settled(t)
	w.send(t, 2, "hello", 0)
	w.settled(t) // the task is kept: the brain is away
	change(t, db, "DELETE FROM app_messages WHERE operator = 'me' AND text = 'look it up'")
	down.Store(false)
	w.send(t, 3, "again", 0)
	waitFor(t, "the answer to a message after the pruned one", func() bool {
		return slices.Contains(w.told(t), "Re: again")
	})
}

// TestToldWithoutTheBrain: that a question is in the app is kept for a brain
// that is away, and doesn't hold up what the operator sends.
func TestToldWithoutTheBrain(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	var w *wisp
	w = run(t, db, passing(), options{brain: asking(30), at: func(step string) {
		if step != "before delivery 1" {
			return
		}
		waitFor(t, "a question that is saved", func() bool {
			s := w.sessions()
			return len(s) == 1 && s[0].State == brain.StateWaiting
		})
		time.Sleep(100 * time.Millisecond)
		w.items.Flush()
		if err := db.Snapshot(context.Background(), path); err != nil {
			t.Error(err)
		}
	}})
	w.send(t, 1, "new clean-up", 0)
	w.heard(t, []string{"Delete it?"}, nil) // a job of the app's asks there only
	thread := w.sessions()[0].Thread
	w.stop(t)

	db = openDB(t, path)
	down := &atomic.Bool{}
	down.Store(true)
	b := asking(30)
	b.n = map[string]int{thread: 1}
	m := passing()
	w = run(t, db, m, options{down: down, brain: b})
	w.send(t, 2, "hello", 0)
	w.settled(t)
	down.Store(false)
	waitFor(t, "the brain that knows of the app's copy", func() bool {
		s := w.sessions()
		return len(s) == 1 && s[0].Question != nil && !s[0].Question.Seen["ios"].IsZero()
	})
	time.Sleep(second)
	w.answers(t, thread, front.SourceApp, time.Now())
	waitFor(t, "the answer", func() bool { return w.count(t, db, answered) == 1 })
}
