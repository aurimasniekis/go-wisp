package live_test

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brainstate"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

var msgID = regexp.MustCompile(`<msg id="(m\d+)"`)

// remind answers each message of an envelope with a reply and a task for the
// brain.
func remind(env string) front.Answer {
	var raw strings.Builder
	for _, m := range msgID.FindAllStringSubmatch(env, -1) {
		fmt.Fprintf(&raw, `<reply to="telegram_chat" re=%q>I will.</reply><task re=%q>Remind them.</task>`, m[1], m[1])
	}
	return front.Answer{Raw: raw.String(), SessionID: "s1", Model: "test"}
}

// reminder is a Front model that answers at once.
type reminder struct{}

func (reminder) Turn(_ context.Context, env string) (front.Answer, error) { return remind(env), nil }
func (reminder) Close() error                                             { return nil }

// thinker is a Front model that answers once it is let go.
type thinker struct {
	// thinking gets a value as a turn starts; the answer waits for let.
	thinking chan struct{}
	let      chan struct{}
	// deaf answers though the turn's context has ended.
	deaf bool
}

func newThinker() *thinker {
	return &thinker{thinking: make(chan struct{}, 8), let: make(chan struct{})}
}

func (s *thinker) Turn(ctx context.Context, env string) (front.Answer, error) {
	s.thinking <- struct{}{}
	done := ctx.Done()
	if s.deaf {
		done = nil
	}
	select {
	case <-done:
		return front.Answer{}, ctx.Err()
	case <-s.let:
		return remind(env), nil
	}
}

func (s *thinker) Close() error { return nil }

// idleBrain is a brain whose turns last until they are cut.
type idleBrain struct{}

func (idleBrain) Start(context.Context, brain.StartSpec) (brain.Conversation, error) {
	return idleBrain{}, nil
}

func (idleBrain) Turn(ctx context.Context, _ string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	<-ctx.Done()
	return brain.TurnResult{}, ctx.Err()
}

func (idleBrain) Close() error { return nil }

// wisp is one run of the live assistants over a database.
type wisp struct {
	*live.Manager
	g     *gateway
	items *trace.DBSink
	once  sync.Once
	// closing, when a test sets it, runs as an assistant's brain closes.
	closing func()
}

// runWisp starts the assistants of newWisp.
func runWisp(t *testing.T, db *store.DB, sess front.Session, tap func(trace.Item)) *wisp {
	t.Helper()
	w := newWisp(t, db, sess, tap)
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The warm-up takes the Front's turn: let it pass before the first message.
	time.Sleep(200 * time.Millisecond)
	return w
}

// newWisp makes the assistants, not started yet, with sess as their Front's
// model; tap, when set, sees every item first.
func newWisp(t *testing.T, db *store.DB, sess front.Session, tap func(trace.Item)) *wisp {
	t.Helper()
	w := &wisp{g: &gateway{}, items: trace.NewDBSink(db, nil)}
	w.Manager = live.New(live.Config{DB: db, Items: tapped{w.items, tap}, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		// Like Claude Code, it does not start for a turn that has ended.
		o.FrontStart = func(ctx context.Context, _, _ string) (front.Session, error) { return sess, ctx.Err() }
		o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
			return idleBrain{}, func() error {
				if w.closing != nil {
					w.closing()
				}
				return nil
			}, nil
		}
		return assistant.Start(ctx, d, o)
	}})
	w.AddGateway(w.g)
	t.Cleanup(func() { w.stop(t) })
	return w
}

// stop closes the assistants, as a shutdown does.
func (w *wisp) stop(t *testing.T) {
	t.Helper()
	w.once.Do(func() {
		within(t, "closing", func() {
			if err := w.Close(); err != nil {
				t.Error(err)
			}
		})
		w.items.Close()
		// A restart takes far more than a millisecond, the grain of the items'
		// times; without this the next run can start within the one in which a
		// message was saved, and takes it for its own to answer.
		time.Sleep(5 * time.Millisecond)
	})
}

func (w *wisp) delivered() []front.Delivery {
	w.g.mu.Lock()
	defer w.g.mu.Unlock()
	return append([]front.Delivery(nil), w.g.got...)
}

type tapped struct {
	next trace.Sink
	tap  func(trace.Item)
}

func (s tapped) Emit(it trace.Item) {
	if s.tap != nil {
		s.tap(it)
	}
	s.next.Emit(it)
}

func say(w *wisp, id string) {
	_, _ = w.Message(context.Background(), "me", front.Msg{ID: id, Source: "telegram_chat", Text: "remind me " + id})
}

// tasks are the brain's saved jobs.
func tasks(t *testing.T, db *store.DB) int {
	t.Helper()
	s, err := brainstate.New(db, "me").Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(s)
}

// answeredOnce restarts over db, expects want deliveries from what the last
// run left, then restarts once more and expects none.
func answeredOnce(t *testing.T, db *store.DB, want int) {
	t.Helper()
	w := runWisp(t, db, reminder{}, nil)
	waitFor(t, "the answers after the restart", func() bool { return len(w.delivered()) >= want })
	time.Sleep(200 * time.Millisecond)
	if got := w.delivered(); len(got) != want {
		t.Errorf("after the restart: %+v, want %d", got, want)
	}
	w.stop(t)
	w = runWisp(t, db, reminder{}, nil)
	time.Sleep(500 * time.Millisecond)
	if got := w.delivered(); len(got) != 0 {
		t.Errorf("given again: %+v", got)
	}
}

// TestShutdownMidTurn: a restart while the Front is answering loses neither
// the message being answered nor one that waits behind it; each is answered
// once after the restart, with its task. A model that never answers, or
// answers after its turn was ended, makes no difference.
func TestShutdownMidTurn(t *testing.T) {
	for _, c := range []struct {
		name     string
		deaf     bool
		messages int
	}{
		{name: "model never answers", messages: 1},
		{name: "model answers anyway", deaf: true, messages: 1},
		{name: "a message waits", messages: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := startDB(t, "me")
			sess := newThinker()
			sess.deaf = c.deaf
			w := runWisp(t, db, sess, nil)
			var said sync.WaitGroup
			said.Go(func() { say(w, "tg-1") })
			<-sess.thinking
			if c.messages > 1 {
				said.Go(func() { say(w, "tg-2") })
				time.Sleep(100 * time.Millisecond) // it waits for the first
			}
			if c.deaf { // it answers well after closing began
				answer := time.AfterFunc(time.Second, func() { close(sess.let) })
				defer answer.Stop()
			}
			w.stop(t)
			within(t, "the turns", said.Wait)
			if got := w.delivered(); len(got) != 0 {
				t.Errorf("delivered while closing: %+v", got)
			}
			if n := tasks(t, db); n != 0 {
				t.Errorf("%d tasks taken from a turn that was cut", n)
			}
			answeredOnce(t, db, c.messages)
			if n := tasks(t, db); n != c.messages {
				t.Errorf("%d tasks, want %d", n, c.messages)
			}
		})
	}
}

// TestShutdownAfterBlock: closing as the Front's answer is being recorded
// still hands its task to the brain and delivers its reply, and neither
// comes again.
func TestShutdownAfterBlock(t *testing.T) {
	db := startDB(t, "me")
	var w *wisp
	var once sync.Once
	closed := make(chan struct{})
	w = runWisp(t, db, reminder{}, func(it trace.Item) {
		if it.Type == "front.block" {
			once.Do(func() {
				go func() { defer close(closed); w.stop(t) }()
				time.Sleep(200 * time.Millisecond)
			})
		}
	})
	out, err := w.Message(t.Context(), "me", front.Msg{ID: "tg-1", Source: "telegram_chat", Text: "remind me"})
	if err != nil || len(out.Problems) != 0 {
		t.Errorf("err %v, problems %v", err, out.Problems)
	}
	<-closed
	if got := w.delivered(); len(got) != 1 || !strings.Contains(got[0].Text, "I will") {
		t.Errorf("delivered: %+v", got)
	}
	if n := tasks(t, db); n != 1 {
		t.Errorf("%d tasks, want 1", n)
	}
	answeredOnce(t, db, 0)
}
