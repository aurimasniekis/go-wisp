package live_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// Without Docker the operator is still answered; the brain starts once the
// daemon is back.
func TestAnswersWithoutTheBrain(t *testing.T) {
	var up atomic.Bool
	docker := func() error {
		if up.Load() {
			return nil
		}
		return fmt.Errorf("%w: Cannot connect to the Docker daemon", assistant.ErrDockerUnavailable)
	}
	sess := &script{answers: []string{`<reply to="telegram_chat" re="m1">I can't do that now.</reply>`}}
	c := newClock()
	started := make(chan struct{}, 1)
	m := live.New(live.Config{DB: startDB(t, "me"), After: c.After, Now: c.Now,
		Probe:   func(context.Context) error { return docker() },
		Started: func() { started <- struct{}{} },
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				if err := docker(); err != nil {
					return nil, nil, err
				}
				return idleBrain{}, func() error { return nil }, nil
			}
			return assistant.Start(ctx, d, o)
		}})
	defer m.Close()
	g := &gateway{}
	m.AddGateway(g)
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	problem := func() string { return strings.Join(m.Problems()["me"], "; ") }
	if p := problem(); !strings.Contains(p, live.BrainDown) || !strings.Contains(p, "Cannot connect") {
		t.Fatalf("problems %q", p)
	}
	if m.Down("me") {
		t.Error("the operator is taken for unanswered")
	}
	out, err := m.Message(t.Context(), "me", front.Msg{ID: "tg-1", Source: "telegram_chat", Text: "water the plants"})
	if err != nil || len(out.Deliveries) != 1 || out.Deliveries[0].Text != "I can't do that now." {
		t.Fatalf("answer %+v %v", out.Deliveries, err)
	}

	// Still away: it goes on asking.
	c.pass(c.next(t))
	// What the brain has to be given is not taken for given.
	for what, err := range map[string]error{
		"a task":     m.GiveTask(t.Context(), "me", front.Task{Re: "app-1", Thread: "job-1", New: true, Text: "Do it."}),
		"shown late": m.ShownLate("me", front.SourceApp, "n-1"),
		"seen":       m.Seen("me", front.SourceApp, "n-1"),
	} {
		if !errors.Is(err, live.ErrNoBrain) || !live.Cut(err) {
			t.Errorf("%s: %v", what, err)
		}
	}

	w := c.next(t)
	up.Store(true)
	c.pass(w)
	within(t, "the brain", func() { <-started })
	if p := problem(); p != "" {
		t.Errorf("problems %q", p)
	}
	if b := m.Brains(); len(b) != 1 || !b[0].Running {
		t.Errorf("brains %+v", b)
	}
}
