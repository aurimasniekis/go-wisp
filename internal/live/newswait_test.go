package live_test

import (
	"context"
	"slices"
	"sync"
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

// telegramSetup switches Telegram on or off and gives the operators in
// accounts one.
func telegramSetup(t *testing.T, db *store.DB, enabled bool, accounts ...string) {
	t.Helper()
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Telegram.Enabled, d.Telegram.APIID, d.Telegram.APIHash = enabled, 1, "${TELEGRAM_API_HASH}"
	for i, o := range d.Operators {
		if slices.Contains(accounts, o.ID) {
			d.Operators[i].Telegram = "@" + o.ID + "_example"
		}
	}
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
}

// cutNews leaves each operator with a piece of news whose telling a stop cut.
func cutNews(t *testing.T, db *store.DB, p *post, operators ...string) {
	t.Helper()
	fronts := map[string]*teller{}
	for _, op := range operators {
		fronts[op] = newTeller(true)
	}
	w := startNews(t, db, p, fronts, nil)
	for _, op := range operators {
		w.ask(t, op)
		got(t, "the turn for the news", fronts[op].telling)
	}
	w.stop(t)
}

func quickTellers() map[string]*teller {
	return map[string]*teller{"me": newTeller(false), "you": newTeller(false)}
}

// TestNewsWaitsForGateway: news given again at a restart waits for Telegram,
// which is still connecting, and doesn't go to the web chat instead.
func TestNewsWaitsForGateway(t *testing.T) {
	db := startDB(t, "me")
	telegramSetup(t, db, true, "me")
	p := &post{}
	cutNews(t, db, p, "me")
	p.connecting.Store(true)
	ready := time.AfterFunc(1500*time.Millisecond, func() { p.connecting.Store(false) })
	defer ready.Stop()
	startNews(t, db, p, quickTellers(), nil)
	waitFor(t, "the news", func() bool { return len(p.news())+len(p.shown()) > 0 })
	if news, web := p.news(), p.shown(); !slices.Equal(news, []string{mine}) || len(web) != 0 {
		t.Errorf("Telegram got %q, the web chat %q", news, web)
	}
}

// TestNewsNotWaitingWithoutTelegram: an operator without Telegram, or with it
// switched off, is told at once.
func TestNewsNotWaitingWithoutTelegram(t *testing.T) {
	for _, c := range []struct {
		name     string
		enabled  bool
		accounts []string
	}{
		{name: "no account", enabled: true},
		{name: "switched off", accounts: []string{"me"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := startDB(t, "me")
			telegramSetup(t, db, c.enabled, c.accounts...)
			p := &post{}
			cutNews(t, db, p, "me")
			p.connecting.Store(true)
			startNews(t, db, p, quickTellers(), nil)
			waitFor(t, "the news", func() bool { return len(p.shown()) == 1 })
		})
	}
}

// TestStopEndsGatewayWait: a stop ends the wait for Telegram at once, and the
// news is left for the next start.
func TestStopEndsGatewayWait(t *testing.T) {
	db := startDB(t, "me")
	telegramSetup(t, db, true, "me")
	p := &post{}
	cutNews(t, db, p, "me")
	p.connecting.Store(true)
	w := startNews(t, db, p, quickTellers(), nil)
	time.Sleep(300 * time.Millisecond) // it is waiting
	w.Drain()
	within(t, "the resume", w.Resumed)
	if news, web := p.news(), p.shown(); len(news)+len(web) != 0 {
		t.Fatalf("told while Telegram was connecting: %q, %q", news, web)
	}
	w.stop(t)
	p.connecting.Store(false)
	toldOnce(t, db, p, mine)
}

// TestSetupChangeEndsGatewayWait: a setup change ends the wait for Telegram at
// once: here the new setup has it switched off, so the news is told then.
func TestSetupChangeEndsGatewayWait(t *testing.T) {
	db := startDB(t, "me")
	telegramSetup(t, db, true, "me")
	p := &post{}
	cutNews(t, db, p, "me")
	p.connecting.Store(true)
	w := startNews(t, db, p, quickTellers(), nil)
	time.Sleep(300 * time.Millisecond) // it is waiting
	if web := p.shown(); len(web) != 0 {
		t.Fatalf("told while Telegram was connecting: %q", web)
	}
	telegramSetup(t, db, false)
	within(t, "the change", func() { w.Changed(t.Context()) })
	waitFor(t, "the news", func() bool { return len(p.shown()) == 1 })
}

// TestSetupChangeKeepsWaitingMessage: a message that waits for Telegram at a
// restart is still answered when a setup change ends that wait.
func TestSetupChangeKeepsWaitingMessage(t *testing.T) {
	db := startDB(t, "me")
	telegramSetup(t, db, true, "me")
	at := time.Now().Add(-time.Minute)
	if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: "operator.message",
		Source: "telegram_chat", Data: map[string]any{"id": "tg-7", "text": "are you there?"}}); err != nil {
		t.Fatal(err)
	}
	p := &post{}
	p.connecting.Store(true)
	w := startNews(t, db, p, quickTellers(), nil)
	time.Sleep(300 * time.Millisecond) // it is waiting
	within(t, "the change", func() { w.Changed(t.Context()) })
	p.connecting.Store(false)
	waitFor(t, "the answer", func() bool {
		var n int
		w.items.Flush()
		if err := db.Read().QueryRowContext(context.Background(),
			`SELECT count(*) FROM items WHERE type = 'front.block' AND json_extract(data, '$.re') = 'tg-7' AND json_extract(data, '$.kind') = 'reply'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	})
}

// TestOneGatewayWaitForAResume: the wait for a gateway that doesn't come is
// one for all that is given again, not one for each.
func TestOneGatewayWaitForAResume(t *testing.T) {
	db := startDB(t, "me", "you")
	telegramSetup(t, db, true, "me", "you")
	p := &post{}
	cutNews(t, db, p, "me", "you")
	p.connecting.Store(true)
	defer live.SetGatewayWait(2 * time.Second)()
	start := time.Now()
	startNews(t, db, p, quickTellers(), nil)
	waitFor(t, "the news", func() bool { return len(p.shown()) == 2 })
	if d := time.Since(start); d < 2*time.Second || d > 3500*time.Millisecond {
		t.Errorf("told after %s, want one wait of 2s", d)
	}
}

// TestInterruptDuringSetupChange: a stop that comes while a setup change waits
// for a send that hangs starts the limit, so that the change ends.
func TestInterruptDuringSetupChange(t *testing.T) {
	defer live.SetTurnWait(500 * time.Millisecond)()
	db := startDB(t, "me")
	p := &post{stuck: true, sending: make(chan struct{}, 1)}
	w := startNews(t, db, p, map[string]*teller{"me": newTeller(false)}, nil)
	w.ask(t, "me")
	got(t, "the send of the news", p.sending)
	changed := make(chan struct{})
	go func() { defer close(changed); w.Changed(context.Background()) }()
	time.Sleep(200 * time.Millisecond) // it waits for the send
	w.Interrupt()
	w.Interrupt()
	got(t, "the change", changed)
}

// TestSetupChangeWhileResuming: a setup change while a message is being
// answered after a restart loses none of those behind it, of any operator, also
// once the resume's time for gateways has passed.
func TestSetupChangeWhileResuming(t *testing.T) {
	for name, limit := range map[string]time.Duration{"within the gateway wait": time.Minute, "past the gateway wait": 100 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			defer live.SetGatewayWait(limit)()
			setupChangeWhileResuming(t)
		})
	}
}

func setupChangeWhileResuming(t *testing.T) {
	t.Helper()
	db := startDB(t, "me", "you")
	at := time.Now().Add(-time.Minute)
	var ids []string
	for _, op := range []string{"me", "you"} {
		for _, id := range []string{"a", "b"} {
			ids = append(ids, op+"-"+id)
			at = at.Add(time.Second)
			if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: op, Type: "operator.message",
				Source: "telegram_chat", Data: map[string]any{"id": op + "-" + id, "text": "are you there?"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	fronts := quickTellers()
	held := fronts["me"]
	held.answering, held.answer = make(chan struct{}, 1), make(chan struct{})
	w := startNews(t, db, &post{}, fronts, nil)
	got(t, "the turn for the first message", held.answering)
	// The assistant that is closed takes a moment.
	w.closing = func() { time.Sleep(300 * time.Millisecond) }
	answer := time.AfterFunc(200*time.Millisecond, func() { close(held.answer) })
	defer answer.Stop()
	within(t, "the change", func() { w.Changed(t.Context()) })
	replies := func(id string) (n int) {
		w.items.Flush()
		if err := db.Read().QueryRowContext(context.Background(),
			`SELECT count(*) FROM items WHERE type = 'front.block' AND json_extract(data, '$.re') = ? AND json_extract(data, '$.kind') = 'reply'`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitFor(t, "the answers", func() bool {
		return !slices.ContainsFunc(ids, func(id string) bool { return replies(id) == 0 })
	})
	w.Resumed()
	for _, id := range ids {
		if n := replies(id); n != 1 {
			t.Errorf("%s: answered %d times", id, n)
		}
	}
}

// TestResumeThatWaited: what was new enough when a resume was asked for is
// answered though an earlier one made it wait past that.
func TestResumeThatWaited(t *testing.T) {
	defer live.SetResumeWindow(2 * time.Second)()
	db := startDB(t, "me")
	items := trace.NewDBSink(db, nil)
	m := live.New(live.Config{DB: db, Items: items, Flush: items.Flush,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return reminder{}, nil }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				return newsBrain{operator: o.Operator}, func() error { return nil }, nil
			}
			return assistant.Start(ctx, d, o)
		}})
	m.AddGateway(&post{})
	t.Cleanup(func() {
		_ = m.Close()
		items.Close()
	})
	at := time.Now()
	if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: "operator.message",
		Source: "telegram_chat", Data: map[string]any{"id": "tg-7", "text": "are you there?"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond) // from before the start
	unlock := m.LockResume()
	release := sync.OnceFunc(unlock)
	defer release()
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond) // an earlier resume still runs
	release()
	waitFor(t, "the answer", func() bool {
		items.Flush()
		var n int
		if err := db.Read().QueryRowContext(context.Background(),
			`SELECT count(*) FROM items WHERE type = 'front.block' AND json_extract(data, '$.re') = 'tg-7'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	})
}
