package mcpcheck_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/mcpcheck"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/migrations"
)

type noArgs struct{}

func TestCheck(t *testing.T) {
	ctx := t.Context()
	srv := mcp.NewServer(&mcp.Implementation{Name: "notes", Version: "v1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "list_notes"}, func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "add_note"}, func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer notes-secret" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer hs.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	http := func(url, token string) tools.Server {
		return tools.Server{Def: settings.MCPServer{Type: "http", URL: url, Headers: map[string]string{"Authorization": "Bearer ${" + token + "}"}}}
	}
	d.MCP = tools.Set{
		"notes":  func() tools.Server { s := http(hs.URL, "NOTES_TOKEN"); s.For = []string{tools.ForWorkers}; return s }(),
		"events": http("https://events.example.com/mcp", "EVENTS_TOKEN"),
		"gone":   {Def: settings.MCPServer{Type: "http", URL: deadURL + "/mcp?key=${GONE_KEY}"}},
		"local":  {Def: settings.MCPServer{Command: "notes-mcp", Args: []string{"--stdio"}}},
	}
	d.Brain.MCP = []string{"notes"}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{"NOTES_TOKEN": "notes-secret", "GONE_KEY": "gone-secret-key"}
	c := mcpcheck.New(mcpcheck.Config{DB: db, Lookup: func(n string) string { return secrets[n] }})
	c.CheckAll(ctx)
	by := map[string]mcpcheck.Result{}
	for _, r := range c.Status() {
		by[r.Name] = r
	}
	if r := by["notes"]; r.State != mcpcheck.StateOK || !slices.Equal(r.Tools, []string{"add_note", "list_notes"}) || !slices.Equal(r.UsedBy, []string{"brain", "workers"}) {
		t.Errorf("notes: %+v", r)
	}
	if r := by["events"]; r.State != mcpcheck.StateNoSecret || !strings.Contains(r.Error, "EVENTS_TOKEN") {
		t.Errorf("events: %+v", r)
	}
	if r := by["gone"]; r.State != mcpcheck.StateFailed || strings.Contains(r.Error, "gone-secret-key") {
		t.Errorf("gone: %+v", r)
	}
	if r := by["local"]; r.State != mcpcheck.StateUntested || !r.OnHost || r.Target != "notes-mcp --stdio" {
		t.Errorf("local: %+v", r)
	}
	if err := c.Healthy(); err == nil || !strings.Contains(err.Error(), "events") || strings.Contains(err.Error(), "local") {
		t.Errorf("healthy: %v", err)
	}
	// A manual check of a stdio server runs it (here: a command that doesn't exist).
	r, err := c.Check(ctx, "local")
	if err != nil || r.State != mcpcheck.StateFailed || !r.OnHost {
		t.Errorf("local check: %+v, %v", r, err)
	}
	if _, err := c.Check(ctx, "nope"); err == nil {
		t.Error("unknown server: no error")
	}
}

// TestCheckAllAndCheckDoNotRace runs the periodic check and a manual check of
// the same server at the same time: CheckAll logs the results it keeps while
// Check writes to them, which -race reports if the two share one map.
func TestCheckAllAndCheckDoNotRace(t *testing.T) {
	ctx := t.Context()
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	d.MCP = tools.Set{
		"gone":  {Def: settings.MCPServer{Type: "http", URL: deadURL + "/mcp"}},
		"gone2": {Def: settings.MCPServer{Type: "http", URL: deadURL + "/other"}},
	}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	c := mcpcheck.New(mcpcheck.Config{DB: db, Lookup: func(string) string { return "" }})
	for range 20 {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			c.CheckAll(ctx)
		}()
		go func() {
			defer wg.Done()
			if _, err := c.Check(ctx, "gone"); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
	}
}
