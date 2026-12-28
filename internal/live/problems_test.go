package live_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

type idleEngine struct{}

func (idleEngine) Start(context.Context, brain.StartSpec) (brain.Conversation, error) {
	return nil, errors.New("not used")
}

// A broken MCP server costs only its own tools: the assistant starts without
// it and says so; an assistant that can't start at all is reported too.
func TestProblems(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", Telegram: "@sam_example"}, {ID: "kim", Name: "Kim Example"}}
	d.Brain.Image = "wisp-brain:test"
	server := func(token string) tools.Server {
		return tools.Server{Def: settings.MCPServer{Type: "http", URL: "https://mcp.example.com/mcp", Headers: map[string]string{"Authorization": "Bearer ${" + token + "}"}}}
	}
	d.MCP = tools.Set{"notes": server("NOTES_TOKEN"), "events": server("EVENTS_TOKEN")}
	d.Brain.MCP = []string{"notes", "events"}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	mem := &trace.Mem{}
	var given []string
	m := live.New(live.Config{DB: db, Items: mem, Lookup: func(n string) string {
		if n == "NOTES_TOKEN" {
			return "notes-secret"
		}
		return ""
	}, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		if o.Operator == "kim" {
			return nil, errors.New("no brain image")
		}
		o.FrontStart = func(context.Context, string, string) (front.Session, error) { return &script{}, nil }
		o.StartBrain = func(_ context.Context, d setup.Data, _ assistant.Lookup) (brain.Engine, func() error, error) {
			given = d.Brain.MCP
			return idleEngine{}, func() error { return nil }, nil
		}
		return assistant.Start(ctx, d, o)
	}})
	defer m.Close()
	if err := m.Start(ctx); err == nil || !strings.Contains(err.Error(), "kim") {
		t.Fatalf("start: %v", err)
	}
	if ops := m.Operators(); len(ops) != 1 || ops[0].ID != "me" {
		t.Fatalf("running: %+v", ops)
	}
	if !slices.Equal(given, []string{"notes"}) {
		t.Errorf("the brain was given %v", given)
	}
	p := m.Problems()
	if len(p["me"]) != 1 || !strings.Contains(p["me"][0], "EVENTS_TOKEN") || strings.Contains(p["me"][0], "notes-secret") {
		t.Errorf("me: %q", p["me"])
	}
	if len(p["kim"]) != 1 || !strings.Contains(p["kim"][0], "didn't start: no brain image") {
		t.Errorf("kim: %q", p["kim"])
	}
	var item bool
	for _, it := range mem.Items() {
		if d, ok := it.Data.(map[string]any); ok && it.Type == "brain.problem" && strings.Contains(fmt.Sprint(d["error"]), "EVENTS_TOKEN") {
			item = true
		}
	}
	if !item {
		t.Error("no brain.problem item")
	}
}
