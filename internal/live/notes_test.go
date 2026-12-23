package live_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

var noteRef = regexp.MustCompile(`<note id="(n\d+)"[^>]*>(News[^<]*)</note>`)

// teller is an operator's Front model: it hands each message to the brain
// and tells the brain's news. hold, when set, is waited for before the news
// is told.
type teller struct {
	hold chan struct{}
	// telling gets a value as a turn about news starts; cut counts those
	// that ended untold.
	telling chan struct{}
	cut     atomic.Int32
	// answering, when set, gets a value as a turn about messages starts, which
	// then waits for answer.
	answering, answer chan struct{}
	// heeds makes that wait end with the turn's context, as a model's does.
	heeds bool
	// envs, when set, gets every turn's input.
	envs chan string
}

func newTeller(held bool) *teller {
	s := &teller{telling: make(chan struct{}, 16)}
	if held {
		s.hold = make(chan struct{})
	}
	return s
}

func (s *teller) Turn(ctx context.Context, env string) (front.Answer, error) {
	if s.envs != nil {
		s.envs <- env
	}
	notes := noteRef.FindAllStringSubmatch(env, -1)
	if len(notes) == 0 {
		if s.answering != nil {
			select {
			case s.answering <- struct{}{}:
			default:
			}
			var cut <-chan struct{}
			if s.heeds {
				cut = ctx.Done()
			}
			select {
			case <-s.answer:
			case <-cut:
				return front.Answer{}, ctx.Err()
			}
		}
		return remind(env), nil
	}
	s.telling <- struct{}{}
	if s.hold != nil {
		select {
		case <-ctx.Done():
			s.cut.Add(1)
			return front.Answer{}, ctx.Err()
		case <-s.hold:
		}
	}
	var raw strings.Builder
	for _, n := range notes {
		raw.WriteString(`<send to="telegram_chat" re="` + n[1] + `">` + n[2] + `</send>`)
	}
	return front.Answer{Raw: raw.String(), SessionID: "s1", Model: "test"}, nil
}

func (s *teller) Close() error { return nil }

// newsBrain is a brain whose job for a task has one piece of news.
type newsBrain struct {
	operator string
	// asks says that the news is a question.
	asks bool
}

func (b newsBrain) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	if spec.Servers["brain"] == nil {
		return idleBrain{}, nil
	}
	ct, st := mcp.NewInMemoryTransports()
	if _, err := spec.Servers["brain"].Connect(ctx, st, nil); err != nil {
		return nil, err
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fake", Version: "v0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	return newsJob{b, cs}, nil
}

type newsJob struct {
	b  newsBrain
	cs *mcp.ClientSession
}

func (j newsJob) Turn(ctx context.Context, _ string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	tool, args := "note", map[string]any{"kind": "tell", "text": "News for " + j.b.operator + "."}
	if j.b.asks {
		tool, args = "ask", map[string]any{"question": "News for " + j.b.operator + "?"}
	}
	if _, err := j.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args}); err != nil {
		return brain.TurnResult{}, err
	}
	return brain.TurnResult{SessionID: "b1", Model: "test"}, nil
}

func (j newsJob) Close() error { return j.cs.Close() }

// post is a telegram gateway that keeps what it sent to every operator.
type post struct {
	mu  sync.Mutex
	got []string
	// stuck makes a send of news last until its context ends.
	stuck   bool
	sending chan struct{}
	// connecting says Telegram is still connecting: what is sent meanwhile
	// goes to web, as the fallback gateway shows it.
	connecting atomic.Bool
	web        []string
	// broken makes every send of news fail, refused makes it fail later.
	broken, refused atomic.Bool
}

func (p *post) Connecting() bool { return p.connecting.Load() }

func (p *post) Channel() string { return "telegram" }

func (p *post) Deliver(ctx context.Context, _ persona.Operator, d front.Delivery, _ string) error {
	if !strings.HasPrefix(d.Text, "News") {
		return nil
	}
	if p.broken.Load() {
		return errors.New("not sent")
	}
	if p.stuck {
		p.sending <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.connecting.Load() {
		p.web = append(p.web, d.Text)
		return nil
	}
	p.got = append(p.got, d.Text)
	if p.refused.Load() {
		d.NotSent()
	}
	return nil
}

func (p *post) shown() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.web)
}

func (p *post) news() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	got := slices.Clone(p.got)
	slices.Sort(got)
	return got
}

type newsroom struct {
	*live.Manager
	items *trace.DBSink
	once  sync.Once
	// closing, when set, runs as an assistant's brain closes.
	closing func()
	// asks makes the brain's news a question.
	asks bool
}

// startNews starts the assistants of db, with the operators' Front models in
// fronts and p to send on; tap, when set, sees every item first.
func startNews(t *testing.T, db *store.DB, p *post, fronts map[string]*teller, tap func(trace.Item)) *newsroom {
	t.Helper()
	w := &newsroom{items: trace.NewDBSink(db, nil)}
	w.Manager = live.New(live.Config{DB: db, Items: tapped{w.items, tap}, Flush: w.items.Flush,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(ctx context.Context, _, _ string) (front.Session, error) { return fronts[o.Operator], ctx.Err() }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				return newsBrain{o.Operator, w.asks}, func() error {
					if w.closing != nil {
						w.closing()
					}
					return nil
				}, nil
			}
			return assistant.Start(ctx, d, o)
		}})
	w.AddGateway(p)
	t.Cleanup(func() { w.stop(t) })
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the warm-up
	return w
}

func (w *newsroom) stop(t *testing.T) {
	t.Helper()
	w.once.Do(func() {
		within(t, "closing", func() {
			if err := w.Close(); err != nil {
				t.Error(err)
			}
		})
		w.items.Close()
		time.Sleep(5 * time.Millisecond) // see wisp.stop
	})
}

// ask has operator's brain get a job, which ends in news, and returns once the
// job's turn has ended: one that a stop or a setup change cuts is run again,
// with its news.
func (w *newsroom) ask(t *testing.T, operator string) {
	t.Helper()
	msg := front.Msg{ID: "tg-" + operator, Source: "telegram_chat", Text: "remind me"}
	if _, err := w.Message(t.Context(), operator, msg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the job's turn", func() bool {
		return slices.ContainsFunc(w.Brains(), func(b live.Brain) bool {
			return b.Operator == operator && slices.ContainsFunc(b.Sessions, func(s brain.SessionView) bool {
				return s.Turns > 0 && s.State != brain.StateActive && s.State != brain.StateQueued
			})
		})
	})
}

func got(t *testing.T, what string, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatal("waiting for " + what)
	}
}

// toldOnce restarts over db and checks that with what p sent before, each
// piece of news in want was told once; a further restart tells nothing.
func toldOnce(t *testing.T, db *store.DB, p *post, want ...string) {
	t.Helper()
	fronts := map[string]*teller{"me": newTeller(false), "you": newTeller(false)}
	w := startNews(t, db, p, fronts, nil)
	waitFor(t, "the news", func() bool { return len(p.news()) >= len(want) })
	time.Sleep(300 * time.Millisecond)
	w.stop(t)
	startNews(t, db, p, fronts, nil)
	time.Sleep(300 * time.Millisecond)
	if news := p.news(); !slices.Equal(news, want) {
		t.Errorf("told %q, want %q", news, want)
	}
}

const mine, yours = "News for me.", "News for you."

// TestStopWhileTellingNews: a stop while both Fronts are telling news, with
// an assistant that is slow to close, loses neither piece.
func TestStopWhileTellingNews(t *testing.T) {
	db := startDB(t, "me", "you")
	p := &post{}
	fronts := map[string]*teller{"me": newTeller(true), "you": newTeller(true)}
	w := startNews(t, db, p, fronts, nil)
	for op, f := range fronts {
		w.ask(t, op)
		got(t, "the turn for the news", f.telling)
	}
	w.closing = func() { time.Sleep(time.Second) }
	// The models answer while the first assistant closes.
	answer := time.AfterFunc(300*time.Millisecond, func() {
		for _, f := range fronts {
			close(f.hold)
		}
	})
	defer answer.Stop()
	w.stop(t)
	toldOnce(t, db, p, mine, yours)
}

// TestDrainCutsNewsTurn: a stop ends the turn about news whose model hangs,
// and waits for it, so that nothing is left for Close to wait for.
func TestDrainCutsNewsTurn(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	f := newTeller(true)
	w := startNews(t, db, p, map[string]*teller{"me": f}, nil)
	w.ask(t, "me")
	got(t, "the turn for the news", f.telling)
	within(t, "draining", w.Drain)
	if n := f.cut.Load(); n != 1 {
		t.Errorf("%d turns for news cut by the time Drain returned, want 1", n)
	}
	w.stop(t)
	toldOnce(t, db, p, mine)
}

// TestDrainWaitsForNewsDelivery: news that is being sent is waited for, for
// no longer than Drain's limit, after which the send is cut.
func TestDrainWaitsForNewsDelivery(t *testing.T) {
	defer live.SetTurnWait(500 * time.Millisecond)()
	db := startDB(t, "me")
	p := &post{stuck: true, sending: make(chan struct{}, 1)}
	w := startNews(t, db, p, map[string]*teller{"me": newTeller(false)}, nil)
	w.ask(t, "me")
	got(t, "the send of the news", p.sending)
	start := time.Now()
	within(t, "draining", w.Drain)
	if d := time.Since(start); d < 400*time.Millisecond {
		t.Errorf("Drain returned after %s, with the news still being sent", d)
	}
	w.stop(t)
}

// TestSetupChangeWhileTellingNews: news whose turn a setup change cuts is
// told by the new assistant, once.
func TestSetupChangeWhileTellingNews(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	f := newTeller(true)
	fronts := map[string]*teller{"me": f}
	w := startNews(t, db, p, fronts, nil)
	w.ask(t, "me")
	got(t, "the turn for the news", f.telling)
	next := newTeller(false)
	fronts["me"] = next
	within(t, "the change", func() { w.Changed(t.Context()) })
	waitFor(t, "the news", func() bool { return len(p.news()) > 0 })
	within(t, "another change", func() { w.Changed(t.Context()) })
	time.Sleep(500 * time.Millisecond)
	if news := p.news(); !slices.Equal(news, []string{mine}) {
		t.Errorf("told %q, want it once", news)
	}
}

// TestSetupChangeAsNewsIsTold: news whose turn ends as a setup change
// replaces the assistant is still sent, once.
func TestSetupChangeAsNewsIsTold(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	var w *newsroom
	var once sync.Once
	changed := make(chan struct{})
	w = startNews(t, db, p, map[string]*teller{"me": newTeller(false)}, func(it trace.Item) {
		if d, _ := it.Data.(map[string]any); it.Type == "front.block" && d["kind"] == front.KindSend {
			once.Do(func() {
				go func() { defer close(changed); w.Changed(context.Background()) }()
				time.Sleep(200 * time.Millisecond)
			})
		}
	})
	w.ask(t, "me")
	got(t, "the change", changed)
	time.Sleep(500 * time.Millisecond)
	if news := p.news(); !slices.Equal(news, []string{mine}) {
		t.Errorf("told %q, want it once", news)
	}
}

// TestNewsCutTwice: news cut by two stops is still told after them.
func TestNewsCutTwice(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	f := newTeller(true)
	w := startNews(t, db, p, map[string]*teller{"me": f}, nil)
	w.ask(t, "me")
	got(t, "the turn for the news", f.telling)
	w.stop(t)
	f = newTeller(true)
	w = startNews(t, db, p, map[string]*teller{"me": f}, nil)
	got(t, "the news given again", f.telling)
	w.stop(t)
	toldOnce(t, db, p, mine)
}

// TestQuestionToldAgain: a question whose telling was cut counts as shown to
// the operator from when it is really told, not from when it was asked: what
// they wrote before that does not answer it.
func TestQuestionToldAgain(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	f := newTeller(true)
	fronts := map[string]*teller{"me": f}
	w := startNews(t, db, p, fronts, nil)
	w.asks = true
	w.Changed(t.Context()) // the assistant again, with a brain that asks
	w.ask(t, "me")
	got(t, "the turn for the question", f.telling)
	cut := time.Now()
	fronts["me"] = newTeller(false)
	within(t, "the change", func() { w.Changed(t.Context()) })
	shown := func() time.Time {
		for _, b := range w.Brains() {
			for _, s := range b.Sessions {
				if s.Question != nil {
					return s.Question.Shown
				}
			}
		}
		return time.Time{}
	}
	waitFor(t, "the question", func() bool { return len(p.news()) == 1 })
	waitFor(t, "it to count as shown", func() bool { return !shown().IsZero() })
	if at := shown(); at.Before(cut) {
		t.Errorf("shown at %s, before it was told (%s)", at, cut)
	}
}

// TestQuestionNotDelivered: a question that couldn't be sent doesn't count as
// shown, so nothing the operator writes is taken for its answer by its time;
// nor does one that Telegram took and then refused.
func TestQuestionNotDelivered(t *testing.T) {
	for _, later := range []bool{false, true} {
		t.Run(map[bool]string{false: "at once", true: "later"}[later], func(t *testing.T) { questionNotDelivered(t, later) })
	}
}

func questionNotDelivered(t *testing.T, later bool) {
	db := startDB(t, "me")
	p := &post{}
	p.broken.Store(!later)
	p.refused.Store(later)
	problem := make(chan struct{}, 16)
	w := startNews(t, db, p, quickTellers(), func(it trace.Item) {
		if it.Type == "gateway.problem" {
			problem <- struct{}{}
		}
	})
	w.asks = true
	w.Changed(t.Context()) // the assistant again, with a brain that asks
	w.ask(t, "me")
	if later {
		waitFor(t, "the send", func() bool { return len(p.news()) == 1 })
	} else {
		got(t, "the failure", problem)
	}
	waitFor(t, "it to count as not shown", func() bool {
		for _, b := range w.Brains() {
			for _, s := range b.Sessions {
				if s.Question != nil {
					return s.Question.Shown.IsZero()
				}
			}
		}
		return false
	})
}
