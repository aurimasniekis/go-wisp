package live_test

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// breakSetup makes the stored setup one that can't be loaded, until the
// returned function puts it back.
func breakSetup(t *testing.T, db *store.DB) (mend func()) {
	t.Helper()
	ctx := context.Background()
	var good string
	if err := db.Read().QueryRowContext(ctx, `SELECT doc FROM resources WHERE kind = ? AND id = 'me'`, setup.KindOperator).Scan(&good); err != nil {
		t.Error(err)
	}
	set := func(doc string) {
		if _, err := db.Write().ExecContext(ctx, `UPDATE resources SET doc = ? WHERE kind = ? AND id = 'me'`, doc, setup.KindOperator); err != nil {
			t.Error(err)
		}
	}
	set(`{"telegram":5}`)
	return func() { set(good) }
}

// A change that loads the setup takes the mark another change left when it
// couldn't: the next call's end doesn't rebuild again.
func TestMarkOfFailedLoadTaken(t *testing.T) {
	db := startDB(t, "me")
	var starts, loads atomic.Int32
	c := newClock()
	m := live.New(live.Config{DB: db, After: c.After, Now: c.Now,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			starts.Add(1)
			return idleStart(ctx, d, o)
		}})
	defer m.Close()
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := make(chan struct{})
	var mend func()
	m.OnLoading(func() {
		switch loads.Add(1) {
		case 1:
			// The other change gets to wait for this one, then the setup breaks.
			go func() { defer close(second); m.Changed(context.Background()) }()
			waitFor(t, "the second change", func() bool { return m.Changes() == 2 })
			mend = breakSetup(t, db)
		case 2:
			mend()
		}
	})
	within(t, "the first change", func() { m.Changed(context.Background()) })
	within(t, "the second change", func() { <-second })
	if n := starts.Load(); n != 2 {
		t.Fatalf("%d starts, want 2", n)
	}
	for _, on := range []bool{true, false} {
		if _, err := m.SetLive(t.Context(), "me", "telegram_call", on); err != nil {
			t.Fatal(err)
		}
	}
	if n := starts.Load(); n != 2 {
		t.Errorf("%d starts after a call, want 2", n)
	}
}

// A change whose setup can't be loaded cuts no start that is under way.
func TestUnreadableSetupCutsNothing(t *testing.T) {
	db := startDB(t, "me")
	entered, release := make(chan struct{}), make(chan struct{})
	var cut atomic.Bool
	c := newClock()
	m := live.New(live.Config{DB: db, After: c.After, Now: c.Now,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				cut.Store(true)
			}
			return idleStart(context.WithoutCancel(ctx), d, o)
		}})
	defer m.Close()
	started := make(chan error, 1)
	go func() { started <- m.Start(context.Background()) }()
	<-entered
	gen := m.Gen()
	breakSetup(t, db)
	changed := make(chan struct{})
	go func() { defer close(changed); m.Changed(context.Background()) }()
	select {
	case <-changed:
	case <-gen.Done():
		t.Error("the start under way was cut")
	case <-time.After(10 * time.Second):
		t.Error("the change hangs")
	}
	close(release)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	<-changed
	if cut.Load() || len(m.Operators()) != 1 {
		t.Errorf("cut %v, operators %v", cut.Load(), m.Operators())
	}
}

// A setup that stays unreadable is in Problems and is warned of again; a call
// and another change meanwhile leave one retry, which Close ends.
func TestSetupStaysUnreadable(t *testing.T) {
	db := startDB(t, "me")
	c := newClock()
	out := &logs{}
	var starts atomic.Int32
	m := live.New(live.Config{DB: db, After: c.After, Now: c.Now, Log: slog.New(slog.NewTextHandler(out, nil)),
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			starts.Add(1)
			return idleStart(ctx, d, o)
		}})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	mend := breakSetup(t, db)
	m.Changed(t.Context())
	if p := m.Problems()[""]; len(p) != 1 || !strings.HasPrefix(p[0], live.SetupUnreadable) {
		t.Errorf("problems %q", m.Problems())
	}
	m.Changed(t.Context())
	for _, on := range []bool{true, false} {
		if _, err := m.SetLive(t.Context(), "me", "telegram_call", on); err != nil {
			t.Fatal(err)
		}
	}
	for spent := time.Duration(0); spent < 11*time.Minute; {
		w := c.next(t)
		spent += w.d
		c.pass(w)
	}
	w := c.next(t)
	select {
	case more := <-c.waits:
		t.Errorf("a second retry waits %v", more.d)
	case <-time.After(100 * time.Millisecond):
	}
	if n := out.count("still doesn't load"); n != 1 || out.count("live: load the setup") != 1 {
		t.Errorf("%d warnings of the retry, %d of the first failure", n, out.count("live: load the setup"))
	}
	mend()
	c.pass(w)
	waitFor(t, "the change", func() bool { return starts.Load() == 2 && len(m.Problems()) == 0 })
	breakSetup(t, db)
	m.Changed(t.Context())
	c.next(t)
	within(t, "Close", func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
}
