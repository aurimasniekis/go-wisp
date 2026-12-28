package live_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

type script struct {
	mu      sync.Mutex
	answers []string
	seen    []string // the envelopes it was given
}

func (s *script) Turn(_ context.Context, env string) (front.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, env)
	if len(s.answers) == 0 {
		return front.Answer{}, errors.New("script: no answer left")
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return front.Answer{Raw: a, SessionID: "s1", Model: "test"}, nil
}

func (s *script) Close() error { return nil }

type gateway struct {
	mu   sync.Mutex
	got  []front.Delivery
	fail map[string]bool
}

func (g *gateway) Channel() string { return "telegram" }

func (g *gateway) Deliver(_ context.Context, op persona.Operator, d front.Delivery, _ string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if op.ID != "me" {
		return errors.New("wrong operator")
	}
	if g.fail[d.Target] {
		return errors.New("voice notes are off")
	}
	g.got = append(g.got, d)
	return nil
}

func TestLive(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", Telegram: "@sam_example"}}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	sess := &script{answers: []string{
		`<reply to="telegram_chat" re="m1">Hi Sam.</reply>`,
		`<reply to="telegram_voice" re="m2">On it.</reply>`,
		`<reply to="web_chat" re="m3">Here.</reply>`,
	}}
	mem := &trace.Mem{}
	m := live.New(live.Config{DB: db, Items: mem, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		if o.State == nil || o.Volume != "wisp-brain-"+o.Operator {
			t.Errorf("the brain is not kept across restarts: state %v, volume %q", o.State, o.Volume)
		}
		o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
		return assistant.Start(ctx, d, o)
	}})
	defer m.Close()
	g := &gateway{fail: map[string]bool{"telegram_voice": true}}
	m.AddGateway(g)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if ops := m.Operators(); len(ops) != 1 || ops[0].Telegram != "@sam_example" {
		t.Fatalf("operators: %+v", ops)
	}
	if _, err := m.Message(ctx, "me", front.Msg{ID: "tg-1", Source: "telegram_chat", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	// A voice note that can't be sent goes to the chat instead.
	if _, err := m.Message(ctx, "me", front.Msg{ID: "tg-2", Source: "telegram_voice", Text: "do it"}); err != nil {
		t.Fatal(err)
	}
	// No web gateway runs here, and web_chat is its own companion.
	if _, err := m.Message(ctx, "me", front.Msg{ID: "tg-3", Source: "web_chat", Text: "where?"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Message(ctx, "nobody", front.Msg{Source: "telegram_chat", Text: "x"}); err == nil {
		t.Fatal("unknown operator: no error")
	}
	g.mu.Lock()
	got := g.got
	g.mu.Unlock()
	if len(got) != 2 || got[0].Text != "Hi Sam." || got[1].Target != "telegram_chat" || got[1].Text != "On it." {
		t.Fatalf("delivered: %+v", got)
	}
	problems := 0
	for _, it := range mem.Items() {
		if it.Type == "gateway.problem" {
			problems++
		}
	}
	if problems != 2 {
		t.Fatalf("%d problems, want 2 (the voice note, the web chat)", problems)
	}
	if bs := m.Brains(); len(bs) != 1 || bs[0].Operator != "me" || bs[0].Sessions == nil {
		t.Errorf("brains: %+v", bs)
	} else if !bs[0].Running {
		if err := m.Wake("me", "", "x"); err == nil {
			t.Error("waking a missing brain: no error")
		}
	}
	if err := m.Wake("nobody", "", "x"); err == nil {
		t.Error("waking an unknown operator's brain: no error")
	}
}
