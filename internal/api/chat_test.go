package api_test

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

var msgID = regexp.MustCompile(`<msg id="([^"]+)" source="(web_chat|api)"`)

// echo answers each web chat message on web_chat.
type echo struct{}

func (echo) Turn(_ context.Context, prompt string) (front.Answer, error) {
	m := msgID.FindAllStringSubmatch(prompt, -1)
	if len(m) == 0 {
		return front.Answer{Raw: "<nothing/>", SessionID: "s1", Model: "test"}, nil
	}
	last := m[len(m)-1]
	return front.Answer{Raw: fmt.Sprintf(`<reply to=%q re=%q>Hello from the assistant.</reply>`, last[2], last[1]), SessionID: "s1", Model: "test"}, nil
}

func (echo) Close() error { return nil }

func TestChat(t *testing.T) {
	var lm *live.Manager
	items := &trace.Mem{}
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return echo{}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })

	if code, _, out := c.do(http.MethodPost, "/chat/nobody/messages", map[string]any{"text": "hi"}); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("an unknown operator: %d %v", code, out)
	}
	code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "  hello  "})
	msg, _ := out["message"].(map[string]any)
	if code != http.StatusOK || msg["text"] != "hello" || msg["from"] != "operator" || msg["id"] == "" {
		t.Fatalf("send: %d %v", code, out)
	}
	sent := msg["id"]
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, _, out = c.do(http.MethodGet, "/chat/me/messages", nil)
		items, _ := out["items"].([]any)
		if len(items) == 2 {
			reply := items[1].(map[string]any)
			if reply["from"] != "persona" || reply["re"] != sent || reply["text"] != "Hello from the assistant." {
				t.Fatalf("reply: %v", reply)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reply: %v", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	first, _ := msg["seq"].(float64)
	_, _, out = c.do(http.MethodGet, fmt.Sprintf("/chat/me/messages?after=%.0f", first), nil)
	if items, _ := out["items"].([]any); len(items) != 1 {
		t.Fatalf("after %.0f: %v", first, out)
	}

	// The API channel, answering after the turn.
	code, _, out = c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "status?", "source": "api", "wait": true})
	replies, _ := out["replies"].([]any)
	if code != http.StatusOK || len(replies) != 1 || replies[0].(map[string]any)["source"] != "api" {
		t.Fatalf("send on api with wait: %d %v", code, out)
	}
	// Both count from when they were sent, not from when the Front got to them.
	when := map[string]string{fmt.Sprint(sent): fmt.Sprint(msg["at"])}
	msg, _ = out["message"].(map[string]any)
	when[fmt.Sprint(msg["id"])] = fmt.Sprint(msg["at"])
	for _, it := range items.Items() {
		if d, _ := it.Data.(map[string]any); it.Type == "operator.message" {
			id := fmt.Sprint(d["id"])
			want, err := time.Parse(time.RFC3339Nano, when[id])
			if got, _ := d["at"].(time.Time); err != nil || !got.Equal(want) {
				t.Errorf("message %s at %v, want %q", id, got, when[id])
			}
			delete(when, id)
		}
	}
	if len(when) != 0 {
		t.Errorf("messages the Front did not get: %v", when)
	}
	_, _, out = c.do(http.MethodGet, "/chat/me/messages?source=api", nil)
	if items, _ := out["items"].([]any); len(items) != 2 {
		t.Fatalf("api messages: %v", out)
	}
	_, _, out = c.do(http.MethodGet, "/chat/me/messages", nil)
	if items, _ := out["items"].([]any); len(items) != 2 {
		t.Fatalf("the web chat got the api's lines: %v", out)
	}
}

func TestChatOff(t *testing.T) {
	c := newServer(t)
	if code, _, _ := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "hi"}); code != http.StatusServiceUnavailable {
		t.Fatalf("send without a chat: %d", code)
	}
}
