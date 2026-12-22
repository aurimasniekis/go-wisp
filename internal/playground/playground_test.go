package playground_test

import (
	"context"
	"errors"
	"github.com/aurimasniekis/go-x/changefeed"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// script is a Front session that answers from a list.
type script struct {
	mu      sync.Mutex
	answers []string
}

func (s *script) Turn(context.Context, string) (front.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.answers) == 0 {
		return front.Answer{}, errors.New("script: no answer left")
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return front.Answer{Raw: a, SessionID: "s1", Model: "test"}, nil
}

func (s *script) Close() error { return nil }

func TestPlayground(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	for i, f := range d.Catalog.Status {
		if f.Name == "activity" {
			d.Catalog.Status[i].Expr = `states["car.driving"] == true ? "driving" : nil`
		}
	}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	sess := &script{answers: []string{
		`<reply to="web_chat" re="m1">Sure, at five.</reply><task re="m1" ability="reminders">remind Sam at 17:00</task>`,
	}}
	items, seen := trace.NewDBSink(db, nil), &trace.Mem{}
	m := playground.New(playground.Config{DB: db, Items: tee{items, seen}, SecretCheck: func(string) error { return nil },
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			if o.SecretCheck == nil {
				t.Error("the assistant got no secret check")
			}
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			return assistant.Start(ctx, d, o)
		}})
	if _, err := m.Get("me"); apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Errorf("get before start: %v", err)
	}
	info, err := m.Start(ctx, "", true) // no brain image: the brain stays off
	if err != nil || info.Operator != "me" || info.Brain {
		t.Fatalf("start: %+v %v", info, err)
	}
	r, err := m.Get("me")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Send(ctx, "fax", "hi", "hi", 0, nil); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("unknown source: %v", err)
	}
	ev, err := r.Send(ctx, "web_chat", "remind me at five", "remind me at five", 0, nil)
	if err != nil || len(ev.Delivery) != 1 || ev.Delivery[0].Text != "Sure, at five." || len(ev.Tasks) != 1 || ev.Tasks[0].Ran {
		t.Fatalf("send: %+v %v", ev, err)
	}
	if ev.Message == nil || ev.Message.Source != "web_chat" || ev.Message.Text != "remind me at five" {
		t.Errorf("the event does not carry the operator's message: %+v", ev.Message)
	}
	for _, it := range seen.Items() {
		if d, _ := it.Data.(map[string]any); it.Type == "operator.message" && ev.Message != nil {
			if got, _ := d["at"].(time.Time); !got.Equal(ev.Message.At) {
				t.Errorf("the Front has the message from %v, sent %v", got, ev.Message.At)
			}
		}
	}
	if _, err := r.SetStatus(ctx, front.Status{"mood": "great"}); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("unknown status field: %v", err)
	}
	if l := m.List(); len(l) != 1 || len(l[0].Status) != 0 {
		t.Errorf("a refused status was kept: %+v", l)
	}
	// States and events feed the computed status, with the brain off too; a computed field can't be set directly.
	if err := r.Event(ctx, "evt.x", nil); err != nil {
		t.Errorf("an event with the brain off: %v", err)
	}
	if err := r.State(ctx, "car.driving", true); err != nil {
		t.Fatal(err)
	}
	if l := m.List(); len(l) != 1 || l[0].Computed["activity"] != "driving" || len(l[0].ComputedFields) != 1 {
		t.Errorf("computed status: %+v", l)
	}
	if _, err := r.SetStatus(ctx, front.Status{"activity": "idle"}); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("setting a computed field: %v", err)
	}
	evs, more := m.Events("me", 0)
	if len(evs) != 3 || evs[1].Kind != "input" || evs[2].Input == nil || evs[2].Input.Value != "true" || more == nil {
		t.Errorf("events: %+v", evs)
	}

	// The prompt is the warm session's.
	pr, err := m.Prompts(ctx, "me")
	if err != nil || !strings.Contains(pr.Front.Prompt, "web_chat") || pr.Front.StartedAt == nil || pr.Next != nil || pr.Brain != nil {
		t.Errorf("prompts: %+v %v", pr.Next, err)
	}

	// A setup change doesn't interrupt the session: the chat says so, once.
	start := m.Since("me")
	m.Changed("the setup changed")
	m.Changed("the setup changed")
	evs, _ = m.Events("me", start+3)
	if len(evs) != 1 || evs[0].Kind != "system" || evs[0].Cause != "setup" {
		t.Errorf("after a change: %+v", evs)
	}
	if l := m.List(); l[0].Changed != "the setup changed" {
		t.Errorf("changed: %+v", l[0])
	}

	// Clearing saves the conversation, empties the log and keeps the states; the setup is the stored one again.
	if _, err := m.Clear(ctx, "me"); err != nil {
		t.Fatal(err)
	}
	evs, _ = m.Events("me", 0)
	if len(evs) != 1 || evs[0].Seq != start+5 || evs[0].Cause != "clear" || len(evs[0].Conversations) != 1 {
		t.Errorf("after a clear: %+v", evs)
	}
	if l := m.List(); len(l) != 1 || l[0].Computed["activity"] != "driving" || l[0].States["car.driving"] != "true" || l[0].Changed != "" {
		t.Errorf("after a clear: %+v", l)
	}
	if err := m.Stop("me"); err != nil {
		t.Fatal(err)
	}
	if _, more := m.Events("me", start+5); more == nil {
		t.Error("a stopped run ended the operator's stream")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, more := m.Events("me", start+5); more != nil {
		t.Error("a closed manager still says more may come")
	}
	items.Close()

	// Its conversation is a playground one, and the real ones don't see it.
	pg := true
	cs, err := conversation.List(ctx, db, conversation.Query{Playground: &pg})
	if err != nil || len(cs) != 1 || cs[0].Source != "web_chat" || cs[0].Summary.Turns != 1 {
		t.Fatalf("playground conversations: %+v %v", cs, err)
	}
	real, err := conversation.New(ctx, conversation.Config{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	sink := &trace.Mem{}
	real2, _ := conversation.New(ctx, conversation.Config{DB: db, Next: sink})
	now := time.Now()
	real2.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Span: "x", Type: "operator.message", Source: "web_chat", Actor: trace.Actor{Kind: trace.ActorOperator}})
	if got := sink.Items()[0].Conversation; got == cs[0].ID || got == "" {
		t.Errorf("a real message joined the playground conversation: %s", got)
	}
	real.Close()
	real2.Close()
}

func TestAffects(t *testing.T) {
	kinds := []string{"source", "settings"}
	for _, c := range []struct {
		ch   changefeed.Change
		want bool
	}{
		{changefeed.Change{Type: "source", Action: changefeed.Updated}, true},
		{changefeed.Change{Type: "prompt", Action: "published"}, true},
		{changefeed.Change{Type: "prompt", Action: "draft_saved"}, false},
		{changefeed.Change{Type: "secret", Action: changefeed.Updated}, true},
		{changefeed.Change{Type: "feedback", Action: changefeed.Created}, false},
	} {
		if got := playground.Affects(c.ch, kinds); got != c.want {
			t.Errorf("%+v: %v, want %v", c.ch, got, c.want)
		}
	}
}
