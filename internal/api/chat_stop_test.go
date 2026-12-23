package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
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

// hangs answers nothing until its turn is ended.
type hangs struct{ thinking chan struct{} }

func (h hangs) Turn(ctx context.Context, _ string) (front.Answer, error) {
	h.thinking <- struct{}{}
	<-ctx.Done()
	return front.Answer{}, ctx.Err()
}

func (hangs) Close() error { return nil }

// A message that a stop cuts is answered after the restart: the chat says so
// instead of that it did not arrive, and a client that waits is told not to
// send it again.
func TestChatCutByStop(t *testing.T) {
	var lm *live.Manager
	items := &trace.Mem{}
	sess := hangs{thinking: make(chan struct{}, 1)}
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			o.State, o.Volume, o.Brain = nil, "", false
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })
	go func() {
		select {
		case <-sess.thinking:
			lm.Drain()
		case <-time.After(10 * time.Second):
		}
	}()
	code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "hello", "source": "api", "wait": true})
	if detail, _ := out["detail"].(string); code != http.StatusServiceUnavailable || !strings.Contains(detail, "don't send it again") {
		t.Errorf("the waiting client: %d %v", code, out)
	}
	_, _, out = c.do(http.MethodGet, "/chat/me/messages?source=api", nil)
	lines := fmt.Sprint(out["items"])
	if !strings.Contains(lines, "it will answer this when it is back") || strings.Contains(lines, "did not reach") {
		t.Errorf("the chat: %s", lines)
	}
	for _, typ := range items.Types() {
		if typ == front.ItemUntaken {
			t.Error("recorded as taken by nobody")
		}
	}
}
