package live_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// brains counts each operator's brain containers, open at once at most.
type brains struct {
	mu        sync.Mutex
	open, max map[string]int
	// starting runs before a container is made; stopping before one is
	// removed.
	starting func(ctx context.Context, operator string) error
	stopping func()
}

func (b *brains) add(operator string, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open == nil {
		b.open, b.max = map[string]int{}, map[string]int{}
	}
	b.open[operator] += n
	b.max[operator] = max(b.max[operator], b.open[operator])
}

// check reports more than one at once for an operator, or other than want
// open now.
func (b *brains) check(t *testing.T, want int, operators ...string) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range operators {
		if b.max[id] > 1 || b.open[id] != want {
			t.Errorf("operator %s: %d open now (want %d), %d at once", id, b.open[id], want, b.max[id])
		}
	}
}

type noBrain struct{}

func (noBrain) Start(context.Context, brain.StartSpec) (brain.Conversation, error) {
	return nil, errors.New("no sessions here")
}

func (b *brains) start() startFunc {
	real := realStart(&script{})
	return func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		operator := o.Operator
		o.StartBrain = func(ctx context.Context, _ setup.Data, _ assistant.Lookup) (brain.Engine, func() error, error) {
			if b.starting != nil {
				if err := b.starting(ctx, operator); err != nil {
					return nil, nil, err
				}
			}
			b.add(operator, 1)
			return noBrain{}, func() error {
				if b.stopping != nil {
					b.stopping()
				}
				b.add(operator, -1)
				return nil
			}, nil
		}
		return real(ctx, d, o)
	}
}

// A retry that finishes after a change replaced it removes what it started
// before the change starts its own.
func TestReplacedAttemptClosesFirst(t *testing.T) {
	db := startDB(t, "me")
	c := newClock()
	var calls atomic.Int32
	blocked, release := make(chan struct{}), make(chan struct{})
	b := &brains{stopping: func() { time.Sleep(200 * time.Millisecond) }}
	b.starting = func(context.Context, string) error {
		switch calls.Add(1) {
		case 1:
			return errors.New("not yet")
		case 2: // the retry: it doesn't hear that it was replaced
			close(blocked)
			<-release
		}
		return nil
	}
	m := live.New(live.Config{DB: db, Start: b.start(), After: c.After, Now: c.Now})
	defer m.Close()
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("started")
	}
	c.pass(c.next(t))
	<-blocked
	gen := m.Gen()
	changed := make(chan struct{})
	go func() { defer close(changed); m.Changed(context.Background()) }()
	<-gen.Done()
	time.Sleep(50 * time.Millisecond) // the change waits for its turn
	close(release)
	within(t, "the change", func() { <-changed })
	b.check(t, 1, "me")
}

// A change that waits for another to finish starting leaves the assistants
// where that one can replace them.
func TestChangeTakesItsTurnFirst(t *testing.T) {
	db := startDB(t, "me")
	b := &brains{}
	m := live.New(live.Config{DB: db, Start: b.start()})
	defer m.Close()
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	unlock := m.LockBuild()
	gen := m.Gen()
	changed := make(chan struct{})
	go func() { defer close(changed); m.Changed(context.Background()) }()
	<-gen.Done()
	time.Sleep(50 * time.Millisecond)
	if ops := m.Operators(); len(ops) != 1 {
		t.Errorf("operators %v while the change waits", ops)
	}
	unlock()
	within(t, "the change", func() { <-changed })
	b.check(t, 1, "me")
}

// Many changes while starts fail and are retried: never two at once.
func TestChangesAndRetries(t *testing.T) {
	db := startDB(t, "kim", "me")
	var fail atomic.Bool
	fail.Store(true)
	b := &brains{stopping: func() { time.Sleep(rand.N(time.Millisecond)) }} //nolint:gosec // jitter
	b.starting = func(context.Context, string) error {
		time.Sleep(rand.N(time.Millisecond))  //nolint:gosec // jitter
		if fail.Load() && rand.IntN(2) == 0 { //nolint:gosec // jitter
			return errors.New("not this time")
		}
		return nil
	}
	m := live.New(live.Config{DB: db, Start: b.start(),
		After: func(time.Duration) <-chan time.Time { return time.After(rand.N(2 * time.Millisecond)) }}) //nolint:gosec // jitter
	defer m.Close()
	_ = m.Start(t.Context())
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 15 {
				time.Sleep(rand.N(3 * time.Millisecond)) //nolint:gosec // jitter
				m.Changed(context.Background())
			}
		})
	}
	wg.Wait()
	fail.Store(false)
	waitFor(t, "both", func() bool { return len(m.Operators()) == 2 })
	time.Sleep(50 * time.Millisecond)
	b.check(t, 1, "kim", "me")
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	b.check(t, 0, "kim", "me")
}
