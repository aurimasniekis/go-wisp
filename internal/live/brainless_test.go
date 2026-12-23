package live_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

	// What the brain has to be given is not taken for given.
	for what, err := range map[string]error{
		"a task":     m.GiveTask(t.Context(), "me", front.Task{Re: "app-1", Thread: "job-1", New: true, Text: "Do it."}),
		"shown late": m.ShownLate("me", front.SourceApp, "n-1"),
		"reported":   m.Reported("me", front.SourceApp, "n-1"),
	} {
		if !errors.Is(err, live.ErrNoBrain) || !live.Cut(err) {
			t.Errorf("%s: %v", what, err)
		}
	}

	// Still away: it goes on asking.
	c.pass(c.next(t))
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

// A daemon that is back while the brain's container still doesn't start takes
// nothing away: the operator is answered all along, also during an attempt, and
// the others' assistants aren't started again.
func TestBrainThatStillCannotStart(t *testing.T) {
	var broken atomic.Bool
	broken.Store(true)
	hold, held := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	starts := map[string]int{}
	reply := func(id string) string { return `<reply to="telegram_chat" re="` + id + `">Here.</reply>` }
	c := newClock()
	m := live.New(live.Config{DB: startDB(t, "kim", "me"), After: c.After, Now: c.Now,
		Probe: func(context.Context) error { return nil },
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			sess := &script{answers: []string{reply("m1"), reply("m2")}}
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				mu.Lock()
				starts[o.Operator]++
				n := starts[o.Operator]
				mu.Unlock()
				if o.Operator == "me" && n == 3 {
					close(held) // an attempt that takes long
					<-hold
				}
				if o.Operator == "me" && broken.Load() {
					return nil, nil, fmt.Errorf("%w: pull access denied", assistant.ErrBrainContainer)
				}
				return idleBrain{}, func() error { return nil }, nil
			}
			return assistant.Start(ctx, d, o)
		}})
	defer m.Close()
	m.AddGateway(&gateway{})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	said := 0
	answered := func(when string) {
		t.Helper()
		said++
		within(t, when, func() {
			out, err := m.Message(t.Context(), "me", front.Msg{ID: fmt.Sprintf("tg-%d", said), Source: "telegram_chat", Text: "hi"})
			if err != nil || len(out.Deliveries) != 1 || out.Deliveries[0].Text != "Here." {
				t.Errorf("%s: %+v %v", when, out.Deliveries, err)
			}
		})
	}
	c.pass(c.next(t))
	w := c.next(t) // the first attempt has ended
	answered("after an attempt")
	if p := strings.Join(m.Problems()["me"], "; "); !strings.Contains(p, "pull access denied") {
		t.Errorf("problems %q", p)
	}
	c.pass(w)
	within(t, "the second attempt", func() { <-held })
	answered("during an attempt")
	close(hold)
	w = c.next(t)
	broken.Store(false)
	c.pass(w)
	for end := time.Now().Add(10 * time.Second); len(m.Problems()) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("problems %v", m.Problems())
		}
	}
	answered("with the brain")
	mu.Lock()
	defer mu.Unlock()
	if starts["kim"] != 1 || starts["me"] != 4 {
		t.Errorf("starts %v", starts)
	}
}

// A setup change that brings the brains back while Docker is being asked leaves
// nothing to start anew.
func TestBrainsBackDuringTheProbe(t *testing.T) {
	var up atomic.Bool
	var starts atomic.Int32
	probed := make(chan struct{}, 1)
	c := newClock()
	var m *live.Manager
	m = live.New(live.Config{DB: startDB(t, "me"), After: c.After, Now: c.Now,
		Probe: func(ctx context.Context) error {
			up.Store(true)
			m.Changed(ctx)
			probed <- struct{}{}
			return nil
		},
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return &script{}, nil }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				starts.Add(1)
				if !up.Load() {
					return nil, nil, assistant.ErrDockerUnavailable
				}
				return idleBrain{}, func() error { return nil }, nil
			}
			return assistant.Start(ctx, d, o)
		}})
	defer m.Close()
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.pass(c.next(t))
	within(t, "the probe", func() { <-probed })
	c.pass(c.next(t)) // it looks again, finds all brains there and ends
	if n := starts.Load(); n != 2 {
		t.Errorf("%d starts", n)
	}
}
