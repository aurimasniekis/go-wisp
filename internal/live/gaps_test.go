package live_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// A first start that can't load the setup is reported and tried again, by the
// manager itself or by the next use.
func TestFirstLoadFails(t *testing.T) {
	for name, use := range map[string]bool{"retried": false, "used again": true} {
		t.Run(name, func(t *testing.T) {
			db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			c := newClock()
			var told atomic.Int32
			m := live.New(live.Config{DB: db, Start: (&brains{}).start(), After: c.After, Now: c.Now,
				Started: func() { told.Add(1) }})
			defer m.Close()
			if err := m.Ensure(); err == nil {
				t.Fatal("started without a setup")
			}
			if m.Running() {
				t.Error("it says the assistants were started")
			}
			if p := m.Problems()[""]; len(p) != 1 || !strings.HasPrefix(p[0], "the assistant didn't start: ") {
				t.Errorf("problems %q", m.Problems())
			}
			w := c.next(t)
			if w.d != 3*time.Second {
				t.Errorf("the retry waits %v", w.d)
			}
			c.pass(w)
			w = c.next(t) // it failed again
			if w.d != 6*time.Second {
				t.Errorf("the second retry waits %v", w.d)
			}
			d := setup.Default()
			d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
			d.Brain.Image = "brain:test"
			if _, err := setup.Seed(t.Context(), setup.NewStores(db), d, "test"); err != nil {
				t.Fatal(err)
			}
			if use {
				if err := m.Ensure(); err != nil {
					t.Fatal(err)
				}
			} else {
				c.pass(w)
			}
			waitFor(t, "the start", func() bool { return told.Load() == 1 })
			if ops := m.Operators(); len(ops) != 1 || !m.Running() || len(m.Problems()) != 0 {
				t.Errorf("operators %v, running %v, problems %v", ops, m.Running(), m.Problems())
			}
		})
	}
}

// A call that starts while a change waits for its turn keeps its assistant
// until it ends; a failed operator's retries go on meanwhile.
func TestCallStartsWhileChangeWaits(t *testing.T) {
	db := startDB(t, "kim", "me")
	c := newClock()
	b := &brains{}
	var fail atomic.Bool
	fail.Store(true)
	b.starting = func(_ context.Context, operator string) error {
		if operator == "kim" && fail.Load() {
			return errors.New("not yet")
		}
		return nil
	}
	var starts atomic.Int32
	start := b.start()
	m := live.New(live.Config{DB: db, After: c.After, Now: c.Now,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			if o.Operator == "me" {
				starts.Add(1)
			}
			return start(ctx, d, o)
		}})
	defer m.Close()
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("kim started")
	}
	c.next(t)
	unlock := m.LockBuild()
	gen := m.Gen()
	changed := make(chan struct{})
	go func() { defer close(changed); m.Changed(context.Background()) }()
	<-gen.Done()
	if _, err := m.SetLive(t.Context(), "me", "telegram_call", true); err != nil {
		t.Fatal(err)
	}
	unlock()
	within(t, "the change", func() { <-changed })
	if n := starts.Load(); n != 1 || !m.Live("me") {
		t.Fatalf("replaced mid-call: %d starts, live %v", n, m.Live("me"))
	}
	w := c.next(t)
	fail.Store(false)
	c.pass(w)
	waitFor(t, "kim", func() bool { return len(m.Operators()) == 2 })
	if _, err := m.SetLive(t.Context(), "me", "telegram_call", false); err != nil {
		t.Fatal(err)
	}
	if n := starts.Load(); n != 2 {
		t.Errorf("%d starts after the call, want 2", n)
	}
	b.check(t, 1, "kim", "me")
}

// A change that comes before there is anything to rebuild takes effect before
// Start returns: the assistants are built again from a new load.
func TestChangeBeforeTracker(t *testing.T) {
	db := startDB(t, "me")
	var starts atomic.Int32
	start := (&brains{}).start()
	m := live.New(live.Config{DB: db, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		starts.Add(1)
		return start(ctx, d, o)
	}})
	defer m.Close()
	m.OnSetupLoaded(func() { m.Changed(context.Background()) })
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := starts.Load(); n != 2 {
		t.Errorf("%d starts when Start returns, want 2", n)
	}
}
