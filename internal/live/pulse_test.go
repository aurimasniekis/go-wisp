package live_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestPulseFeed: an operator with a pulse section gets a feed over the
// setup's MCP server (streamable HTTP, its token from a secret), and the
// console sees what it read.
func TestPulseFeed(t *testing.T) {
	ctx := t.Context()
	var authed, unauthed atomic.Int32
	srv := mcp.NewServer(&mcp.Implementation{Name: "pulse", Version: "v0"}, nil)
	reply := func(v any) *mcp.CallToolResult {
		b, _ := json.Marshal(v)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "list_states"}, func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
		return reply(map[string]any{"states": []any{map[string]any{"name": "home.away", "value": true}}}), nil, nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "search_events"}, func(_ context.Context, _ *mcp.CallToolRequest, in map[string]any) (*mcp.CallToolResult, any, error) {
		if in["subject"] != "evt.home.>" {
			return nil, nil, context.Canceled
		}
		return reply(map[string]any{"events": []any{map[string]any{"id": "e1", "subject": "evt.home.door.opened",
			"stream_time": time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano), "data": `{"door":"back"}`}}}), nil, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pulse-test-token" {
			unauthed.Add(1)
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		authed.Add(1)
		h.ServeHTTP(w, r)
	}))
	defer hs.Close()

	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.MCP = tools.Set{"pulse": {Def: settings.MCPServer{Type: settings.TransportHTTP, URL: hs.URL,
		Headers: map[string]string{"Authorization": "Bearer ${PULSE_TOKEN}"}}}}
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", Pulse: &persona.PulseFeed{MCP: "pulse", Subject: "evt.home.>", Every: time.Second}}}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	lookup := func(name string) string {
		if name == "PULSE_TOKEN" {
			return "pulse-test-token"
		}
		return ""
	}
	m := live.New(live.Config{DB: db, Lookup: lookup, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		o.Brain = false // no container here; the feed still feeds the status
		o.FrontStart = func(context.Context, string, string) (front.Session, error) { return &script{}, nil }
		return assistant.Start(ctx, d, o)
	}})
	defer m.Close()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var got *live.Brain
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		bs := m.Brains()
		if len(bs) == 1 && bs[0].Pulse != nil && bs[0].Pulse.Events == 1 {
			got = &bs[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got == nil {
		t.Fatalf("the feed read nothing: %+v", m.Brains())
	}
	if p := got.Pulse; !p.Connected || p.Error != "" || p.Subject != "evt.home.>" {
		t.Errorf("status %+v", p)
	}
	if authed.Load() == 0 || unauthed.Load() != 0 {
		t.Errorf("requests: %d with the token, %d without", authed.Load(), unauthed.Load())
	}
}
