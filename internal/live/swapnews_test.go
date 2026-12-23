package live_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// brainless starts an assistant without its brain, which can start from when up
// is set; starting, when set, runs as each later brain does.
func brainless(t *testing.T, db *store.DB, p *post, c *clock, up *atomic.Bool, starting func(*live.Manager)) *newsroom {
	t.Helper()
	w := &newsroom{items: trace.NewDBSink(db, nil)}
	w.Manager = live.New(live.Config{DB: db, Items: w.items, Flush: w.items.Flush, After: c.After, Now: c.Now,
		Probe: func(context.Context) error { return nil },
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return newTeller(false), nil }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				if !up.Load() {
					return nil, nil, assistant.ErrDockerUnavailable
				}
				if starting != nil {
					starting(w.Manager)
				}
				return newsBrain{operator: o.Operator}, func() error { return nil }, nil
			}
			return assistant.Start(ctx, d, o)
		}})
	w.AddGateway(p)
	t.Cleanup(func() { w.stop(t) })
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return w
}

// The brain that comes long after the start, in an assistant put in the place of
// the one without, has its news wait for Telegram too.
func TestNewsOfALateBrainWaitsForTelegram(t *testing.T) {
	db := startDB(t, "me")
	telegramSetup(t, db, true, "me")
	p := &post{}
	p.connecting.Store(true)
	c := newClock()
	var up atomic.Bool
	w := brainless(t, db, p, c, &up, nil)
	next := c.next(t)
	c.mu.Lock()
	c.now = c.now.Add(time.Hour)
	c.mu.Unlock()
	up.Store(true)
	c.pass(next)
	waitFor(t, "the brain", func() bool { return len(w.Problems()) == 0 })
	w.ask(t, "me")
	time.Sleep(300 * time.Millisecond) // it is waiting
	if web := p.shown(); len(web) != 0 {
		t.Fatalf("the web chat got %q", web)
	}
	p.connecting.Store(false)
	waitFor(t, "the news", func() bool { return len(p.news()) == 1 })
}

// A note of a replacement's brain is told, once, by the next one when a call kept
// the first from being put in place.
func TestNoteOfADroppedReplacement(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	c := newClock()
	var up atomic.Bool
	var starts atomic.Int32
	w := brainless(t, db, p, c, &up, func(m *live.Manager) {
		if starts.Add(1) > 1 {
			return
		}
		now := time.Now()
		if err := trace.Insert(context.Background(), db, trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Type: "brain.note",
			Data: front.Note{ID: "note-1", Thread: "job-1", Kind: front.NoteTell, Text: mine}}); err != nil {
			t.Error(err)
		}
		if _, err := m.SetLive(context.Background(), "me", "telegram_call", true); err != nil {
			t.Error(err)
		}
	})
	next := c.next(t)
	up.Store(true)
	c.pass(next)
	next = c.next(t) // the replacement was closed
	if starts.Load() != 1 || len(w.Problems()) == 0 {
		t.Fatalf("%d starts, problems %v", starts.Load(), w.Problems())
	}
	if _, err := w.SetLive(t.Context(), "me", "telegram_call", false); err != nil {
		t.Fatal(err)
	}
	c.pass(next)
	waitFor(t, "the note", func() bool { return len(p.news()) > 0 })
	time.Sleep(300 * time.Millisecond)
	if news := p.news(); !slices.Equal(news, []string{mine}) {
		t.Errorf("told %q", news)
	}
}

// The wait for Telegram is over in time for an operator whose assistant is there,
// also while another one's first start hangs.
func TestEarlyWaitBesideASlowStart(t *testing.T) {
	defer live.SetFirstWait(0)()
	db := startDB(t, "kim", "me")
	telegramSetup(t, db, true, "kim", "me")
	p := &post{}
	p.connecting.Store(true)
	hanging := make(chan struct{})
	w := &newsroom{items: trace.NewDBSink(db, nil)}
	w.Manager = live.New(live.Config{DB: db, Items: w.items, Flush: w.items.Flush,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			if o.Operator == "me" {
				close(hanging)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return newTeller(false), nil }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				return newsBrain{operator: o.Operator}, func() error { return nil }, nil
			}
			return assistant.Start(ctx, d, o)
		}})
	w.AddGateway(p)
	started := make(chan struct{})
	go func() { defer close(started); _ = w.Start(context.Background()) }()
	t.Cleanup(func() { w.stop(t); <-started })
	<-hanging
	if _, err := w.Message(t.Context(), "kim", front.Msg{ID: "tg-1", Source: "telegram_chat", Text: "remind me"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the news", func() bool { return len(p.shown()) == 1 })
}
