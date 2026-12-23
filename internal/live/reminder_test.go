package live_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brainstate"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// turns is a brain engine that keeps what its sessions were given.
type turns struct {
	mu    sync.Mutex
	given []string
}

func (e *turns) Start(context.Context, brain.StartSpec) (brain.Conversation, error) { return e, nil }

func (e *turns) Turn(_ context.Context, text string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.given = append(e.given, text)
	return brain.TurnResult{SessionID: "c1"}, nil
}

func (e *turns) Close() error { return nil }

func (e *turns) count(s string) (n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, text := range e.given {
		n += strings.Count(text, s)
	}
	return n
}

// A reminder saved before the restart, due while the assistant could not
// start, runs once when it starts late, and not again after a change.
func TestSavedReminderAfterLateStart(t *testing.T) {
	db := startDB(t, "me")
	due := time.Now().Add(-time.Minute)
	if err := brainstate.New(db, "me").Save(t.Context(), []brain.SessionView{{Thread: "r1", Purpose: "a reminder",
		State: brain.StateIdle, Started: due.Add(-time.Hour), Timers: []brain.Timer{{ID: "t1", At: due, Note: "water the plants"}}}}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	down := true
	eng := &turns{}
	c := newClock()
	real := realStart(&script{})
	m := live.New(live.Config{DB: db, Lookup: apiKey, After: c.After, Now: c.Now,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				mu.Lock()
				defer mu.Unlock()
				if down {
					return nil, nil, errors.New("docker is down")
				}
				return eng, func() error { return nil }, nil
			}
			return real(ctx, d, o)
		}})
	defer m.Close()
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("started")
	}
	w := c.next(t)
	if n := eng.count("water the plants"); n != 0 {
		t.Fatalf("the reminder ran %d times without a brain", n)
	}
	mu.Lock()
	down = false
	mu.Unlock()
	c.pass(w)
	waitFor(t, "the reminder", func() bool { return eng.count("water the plants") > 0 })
	m.Changed(t.Context())
	time.Sleep(300 * time.Millisecond)
	if n := eng.count("water the plants"); n != 1 {
		t.Errorf("the reminder ran %d times, want once", n)
	}
}
