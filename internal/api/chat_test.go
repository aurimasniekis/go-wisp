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
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

var msgID = regexp.MustCompile(`<msg id="([^"]+)" source="web_chat"`)

// echo answers each web chat message on web_chat.
type echo struct{}

func (echo) Turn(_ context.Context, prompt string) (front.Answer, error) {
	m := msgID.FindAllStringSubmatch(prompt, -1)
	if len(m) == 0 {
		return front.Answer{Raw: "<nothing/>", SessionID: "s1", Model: "test"}, nil
	}
	return front.Answer{Raw: fmt.Sprintf(`<reply to="web_chat" re=%q>Hello from the assistant.</reply>`, m[len(m)-1][1]), SessionID: "s1", Model: "test"}, nil
}

func (echo) Close() error { return nil }

func TestChat(t *testing.T) {
	var lm *live.Manager
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return echo{}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live, d.Chat = lm, webchat.New()
		lm.AddGateway(d.Chat)
	})
	t.Cleanup(func() { _ = lm.Close() })

	if code, _, out := c.do(http.MethodPost, "/chat/nobody/messages", map[string]any{"text": "hi"}); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("an unknown operator: %d %v", code, out)
	}
	code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "  hello  "})
	if code != http.StatusOK || out["text"] != "hello" || out["from"] != "operator" || out["id"] == "" {
		t.Fatalf("send: %d %v", code, out)
	}
	sent := out["id"]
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
	_, _, out = c.do(http.MethodGet, "/chat/me/messages?after=1", nil)
	if items, _ := out["items"].([]any); len(items) != 1 {
		t.Fatalf("after 1: %v", out)
	}
}

func TestChatOff(t *testing.T) {
	c := newServer(t)
	if code, _, _ := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "hi"}); code != http.StatusServiceUnavailable {
		t.Fatalf("send without a chat: %d", code)
	}
}
