package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// answering is an assistant whose turns begin at once and last until the test
// says what they answer; "" is nothing.
type answering struct {
	iosapp.Assistants
	gw  *iosapp.Gateway
	say chan string
	// stopped ends the turns under way, as a stop of the assistants does: the
	// gateway gives them a context that doesn't end.
	stopped <-chan struct{}
}

func (*answering) Sessions(string) ([]brain.SessionView, bool) { return nil, true }

func (a *answering) Ensure() error   { return nil }
func (a *answering) Has(string) bool { return true }
func (a *answering) Emit(trace.Item) {}
func (a *answering) Source(_, source string) (front.Source, bool) {
	return front.Source{Channel: front.ChannelApp}, source == front.SourceApp
}

func (a *answering) Message(ctx context.Context, operator string, m front.Msg) (front.Output, error) {
	items := a.gw.Items(trace.Discard)
	items.Emit(trace.Item{Trace: operator, Span: m.ID, Type: "operator.message", Data: map[string]any{"id": m.ID}})
	items.Emit(trace.Item{Trace: operator, Span: m.ID, Type: "front.turn"})
	select {
	case text := <-a.say:
		if text == "" {
			return front.Output{}, nil
		}
		return front.Output{}, a.gw.Deliver(ctx, persona.Operator{ID: operator},
			front.Delivery{Kind: front.KindReply, Target: front.SourceApp, Re: m.ID, Text: text, N: 1}, "turn-"+m.ID)
	case <-a.stopped:
		return front.Output{}, context.Canceled
	case <-ctx.Done():
		return front.Output{}, ctx.Err()
	}
}

// appProgressServer is appStreamServer with the app's gateway and an assistant.
func appProgressServer(t *testing.T) (*client, *answering) {
	t.Helper()
	a := &answering{say: make(chan string)}
	var deps *api.Deps
	c := newServerWith(t, func(d *api.Deps) {
		api.SetAppStreamRepeat(d, 20*time.Millisecond)
		d.IOSApp = iosapp.New(iosapp.Config{DB: d.DB, App: d.AppLog, Poll: 10 * time.Millisecond})
		deps = d
	})
	ctx, cancel := context.WithCancel(context.Background())
	a.gw, a.stopped = deps.IOSApp, ctx.Done()
	t.Cleanup(func() { cancel(); a.gw.Close() })
	if err := a.gw.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	return c, a
}

// untilProgress reads up to a progress event in state, and returns it and what
// came before.
func (s *stream) untilProgress(state string) (before []frame, data map[string]any) {
	s.t.Helper()
	for {
		f := s.next()
		if f.event == "progress" {
			env := f.envelope(s.t)
			data = env["data"].(map[string]any)
			if f.id != "" || env["type"] != "progress" || env["cursor"] == "" {
				s.t.Fatalf("progress %+v", f)
			}
			if data["state"] == state {
				return before, data
			}
		}
		before = append(before, f)
	}
}

// untilRow reads up to the assistant's row.
func (s *stream) untilRow() map[string]any {
	s.t.Helper()
	for {
		f := s.next()
		if f.event != "message" {
			continue
		}
		if row := f.envelope(s.t)["data"].(map[string]any); row["from"] == "assistant" {
			return row
		}
	}
}

// The stream tells of progress after the rows it is about, again and again,
// lists it in ready, and ends it with the row or with an outcome.
func TestAppStreamProgress(t *testing.T) {
	t.Parallel()
	c, a := appProgressServer(t)
	s := c.events("/app/me/events?cursor=0-0")
	if _, ready := s.untilReady(); len(ready.envelope(t)["data"].(map[string]any)["progress"].([]any)) != 0 {
		t.Fatalf("ready: %s", ready.data)
	}

	if st, _, body := c.do("POST", "/app/me/messages", sendBody("1", nil)); st != 201 {
		t.Fatalf("send: %d %v", st, body)
	}
	before, p := s.untilProgress("thinking")
	row := 0
	for _, f := range before {
		if f.event == "message" {
			row++
		}
	}
	id, _ := p["id"].(string)
	if since, _ := p["since"].(string); row == 0 || id == "" || p["holds"] != true || p["message"] != float64(1) ||
		p["chat"] != float64(1) || !appTimePattern.MatchString(since) || p["outcome"] != nil {
		t.Fatalf("progress %v after %v", p, ids(before))
	}
	for range 2 { // unchanged, and sent again
		if _, again := s.untilProgress("thinking"); again["id"] != id || again["since"] != p["since"] {
			t.Fatalf("again: %v", again)
		}
	}

	other := c.events("/app/me/events?cursor=0-0")
	stored, ready := other.untilReady()
	open := ready.envelope(t)["data"].(map[string]any)["progress"].([]any)
	if len(stored) == 0 || len(open) != 1 || open[0].(map[string]any)["id"] != id || ready.id != "" {
		t.Fatalf("ready after %v: %s", ids(stored), ready.data)
	}

	a.say <- "Yes."
	for _, st := range []*stream{s, other} {
		if answer := st.untilRow(); answer["progress"] != id {
			t.Fatalf("answer %v", answer)
		}
	}

	// The next message has its own, which ends without a row. Nothing more is
	// said of the first.
	if st, _, body := c.do("POST", "/app/me/messages", sendBody("2", nil)); st != 201 {
		t.Fatalf("send: %d %v", st, body)
	}
	before, next := s.untilProgress("thinking")
	for _, f := range before {
		if f.event == "progress" && f.envelope(t)["data"].(map[string]any)["id"] == id {
			t.Fatalf("the ended progress again: %s", f.data)
		}
	}
	if next["id"] == id {
		t.Fatal("an ended id is back")
	}
	a.say <- ""
	_, ended := s.untilProgress("ended")
	if ended["id"] != next["id"] || ended["outcome"] != "no_message" || ended["holds"] != false {
		t.Fatalf("ended: %v", ended)
	}

	// A new connection lists none, and says no end for what ended meanwhile.
	_, ready = c.events("/app/me/events?cursor=0-0").untilReady()
	if open := ready.envelope(t)["data"].(map[string]any)["progress"].([]any); len(open) != 0 {
		t.Fatalf("ready: %s", ready.data)
	}
}
