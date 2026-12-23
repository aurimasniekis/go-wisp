package live_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// An operator whose assistant failed to start is still one of the setup's.
func TestConfiguredWhileDown(t *testing.T) {
	set, _ := fakeDocker(t)
	set(dockerDown)
	m := live.New(live.Config{DB: startDB(t, "me"), Lookup: apiKey, Start: realStart(&script{}),
		After: func(time.Duration) <-chan time.Time { return nil }})
	t.Cleanup(func() { _ = m.Close() })
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("it started")
	}
	if ops := m.Configured(); len(ops) != 1 || ops[0].ID != "me" || !m.Down("me") {
		t.Errorf("configured %+v, down %v", ops, m.Down("me"))
	}
	if len(m.Operators()) != 0 {
		t.Errorf("running %+v", m.Operators())
	}
}

// A setup change during a slow first start starts anew, and nobody waits for
// that to know the operators.
func TestConfiguredDuringAChangeOfASlowStart(t *testing.T) {
	var starts atomic.Int32
	starting := make(chan struct{}, 2)
	m := live.New(live.Config{DB: startDB(t, "me"),
		Start: func(ctx context.Context, _ setup.Data, _ assistant.Options) (*assistant.Assistant, error) {
			starts.Add(1)
			starting <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}})
	started, changed := make(chan struct{}), make(chan struct{})
	go func() { defer close(started); _ = m.Start(context.Background()) }()
	<-starting
	go func() { defer close(changed); m.Changed(context.Background()) }()
	<-starting // the change's own start
	within(t, "Configured", func() {
		if ops := m.Configured(); len(ops) != 1 || ops[0].ID != "me" {
			t.Errorf("configured %+v", ops)
		}
	})
	if err := m.Close(); err != nil {
		t.Error(err)
	}
	<-started
	<-changed
}
