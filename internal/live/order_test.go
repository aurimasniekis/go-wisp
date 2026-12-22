package live_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// With Telegram off nothing starts the assistants, and a setup or secret
// change still says so: it starts none, and the later start uses it.
func TestChangeBeforeStart(t *testing.T) {
	set, _ := fakeDocker(t)
	set(dockerDown)
	db := startDB(t, "me")
	c := newClock()
	var starts atomic.Int32
	real := realStart(&script{})
	m := live.New(live.Config{DB: db, Lookup: apiKey, After: c.After, Now: c.Now,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			starts.Add(1)
			return real(ctx, d, o)
		}})
	defer m.Close()
	m.Changed(t.Context())
	if n := starts.Load(); n != 0 || len(m.Operators()) != 0 {
		t.Fatalf("a change started the assistants: %d starts", n)
	}
	set(dockerUp)
	if err := m.Ensure(); err != nil {
		t.Fatal(err)
	}
	if ops := m.Operators(); len(ops) != 1 || starts.Load() != 1 {
		t.Fatalf("operators %v, %d starts", ops, starts.Load())
	}
	m.Changed(t.Context())
	if ops := m.Operators(); len(ops) != 1 || starts.Load() != 2 {
		t.Fatalf("after a change: operators %v, %d starts", ops, starts.Load())
	}
}

// A change made at any moment around the start takes effect: the assistant
// that runs in the end was started after it.
func TestChangeAroundStart(t *testing.T) {
	db := startDB(t, "me")
	for i := range 40 {
		var version, ran atomic.Int32
		real := realStart(&script{})
		m := live.New(live.Config{DB: db, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			ran.Store(version.Load())
			o.Brain = false
			return real(ctx, d, o)
		}})
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := m.Ensure(); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			time.Sleep(time.Duration(i) * 50 * time.Microsecond)
			version.Store(1)
			m.Changed(context.Background())
		})
		wg.Wait()
		if ops := m.Operators(); len(ops) != 1 || ran.Load() != 1 {
			t.Fatalf("round %d: operators %v, the running one saw version %d", i, ops, ran.Load())
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
