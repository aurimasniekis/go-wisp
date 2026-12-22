package claude_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/front/claude"
)

// TestHungProcess: the context cuts a turn and a start that get no answer,
// and closing the session ends a process that reads nothing and ignores
// SIGTERM. The Front's limits rest on both.
func TestHungProcess(t *testing.T) {
	t.Parallel()
	hungConfig := func(t *testing.T, script ...headlesstest.Step) claude.Config {
		t.Helper()
		fake, err := headlesstest.New(script)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fake.Close() })
		return claude.Config{Options: []headless.Option{headless.WithBinary(fake.Path()), headless.WithShutdownGrace(100 * time.Millisecond)}}
	}
	t.Run("turn", func(t *testing.T) {
		t.Parallel()
		s, err := claude.Start(t.Context(), hungConfig(t, headlesstest.IgnoreSIGTERM(), headlesstest.Handshake(),
			headlesstest.Expect("user"), headlesstest.Hang()), "haiku", "prompt")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := s.Turn(ctx, "hi"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("turn: %v", err)
		}
		closed := make(chan error, 1)
		go func() { closed <- s.Close() }() // it returns once the process has exited
		select {
		case <-closed:
		case <-time.After(30 * time.Second):
			t.Fatal("the process is still running")
		}
	})
	t.Run("start", func(t *testing.T) {
		t.Parallel()
		cfg := hungConfig(t, headlesstest.Hang())
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := claude.Start(ctx, cfg, "haiku", "prompt"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("start: %v", err)
		}
	})
}
