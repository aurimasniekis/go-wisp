package setup_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"gopkg.in/yaml.v3"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func operator() persona.Operator {
	return persona.Operator{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}
}

func TestDefault(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	if err := d.Catalog.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "no operator") {
		t.Errorf("the default has no operator: err = %v", err)
	}
	d.Operators = []persona.Operator{operator()}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	c, p, o, err := d.For("")
	if err != nil {
		t.Fatal(err)
	}
	if o.Persona != setup.DefaultPersona || p.Name != "Assistant" || len(p.Values) == 0 {
		t.Errorf("operator %+v, persona %q with %d values", o, p.Name, len(p.Values))
	}
	for _, routing := range []string{front.Declared, front.Implied} {
		c.Settings.Routing = routing
		prompt, err := front.RenderPrompt(c, p, o)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"You are Assistant", "`telegram_video_call`", "bubble ≤12 words", "`in_meeting`", "| `reminders` |",
			"Never ask for ids;", `"Great question"`, "Call them \"Sam\""} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s prompt misses %q", routing, want)
			}
		}
		if routing == front.Declared && !strings.Contains(prompt, `<call via="telegram_call"`) {
			t.Error("declared prompt misses the call example")
		}
	}
}

// TestLegacyBrainMCP: a setup file's brain.mcp puts its servers for the brain.
func TestLegacyBrainMCP(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../wisp.setup.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(b), "mcp: {}\n", "mcp:\n  notes: {type: http, url: https://notes.example.com/mcp}\n  other: {type: http, url: https://other.example.com/mcp}\n", 1)
	src = strings.Replace(src, "  routines:\n", "  mcp: [notes]\n  routines:\n", 1)
	path := filepath.Join(t.TempDir(), "setup.yaml")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := setup.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Brain.MCP, []string{"notes"}) || !reflect.DeepEqual(d.MCP["notes"].For, []string{tools.ForBrain}) || len(d.MCP["other"].For) != 0 {
		t.Errorf("brain %q, servers %+v", d.Brain.MCP, d.MCP)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(src, "mcp: [notes]", "mcp: [nope]", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := setup.ReadFile(path); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("unknown server in brain.mcp: %v", err)
	}
}

func TestExampleFile(t *testing.T) {
	t.Parallel()
	d, err := setup.ReadFile("../../wisp.setup.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if d.Operators[0].CallAs != "Sam" || len(d.Catalog.Abilities) != 2 || len(d.Catalog.Sources) != 8 {
		t.Errorf("operator %+v, %d abilities, %d sources", d.Operators[0], len(d.Catalog.Abilities), len(d.Catalog.Sources))
	}
	b := d.Brain
	if b.Image != "wisp-brain:latest" || b.TurnTimeout != 10*time.Minute || b.AskWait["low"] != 24*time.Hour || len(b.Routines) != 1 {
		t.Errorf("brain %+v", b)
	}
	if len(b.MCP) != 0 || len(d.MCP) != 0 {
		t.Errorf("the example has servers: mcp %q, servers %+v", b.MCP, d.MCP)
	}
	if d.Operators[0].Zone != "Europe/Berlin" {
		t.Errorf("zone %q", d.Operators[0].Zone)
	}
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A private persona bundle elsewhere on disk, named by a relative path.
func TestReadFileBundle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, root, "private/personas/robin/persona.yaml", "id: robin\nname: Robin\nsummary: You are Robin.\n")
	path := write(t, root, "conf/wisp.setup.yaml", `
operator: {id: me, name: Sam Rivera, persona: robin}
personas:
  - path: ../private/personas/robin
front: {model: sonnet, routing: implied, retries: 2, quiet_to: telegram_chat, call_via: telegram_call, note_routes: [{to: desktop_text}]}
`)
	d, err := setup.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, p, _, err := d.For("me")
	if err != nil || p.Name != "Robin" || len(p.Never) == 0 {
		t.Errorf("persona %q (%d never), %v", p.Name, len(p.Never), err)
	}
	if d.Catalog.Settings.Model != "sonnet" || len(d.Catalog.Status) == 0 {
		t.Errorf("settings %+v, %d status fields", d.Catalog.Settings, len(d.Catalog.Status))
	}
}

func TestReadFileErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"unknown key":       "operator: {id: me, name: Sam}\nfrnt: {}\n",
		"unknown persona":   "operator: {id: me, name: Sam, persona: nobody}\n",
		"bad source":        "operator: {id: me, name: Sam}\nfront: {model: haiku, routing: declared, quiet_to: fax, call_via: telegram_call}\n",
		"no bundle":         "operator: {id: me, name: Sam}\npersonas: [{path: missing}]\n",
		"no operator":       "abilities: []\n",
		"bad zone":          "operator: {id: me, name: Sam, zone: Local}\n",
		"bad ask wait":      "operator: {id: me, name: Sam}\nbrain: {ask_wait: {urgent: 5m}}\n",
		"bad routine":       "operator: {id: me, name: Sam}\nbrain: {routines: [{id: r, description: x}]}\n",
		"unknown server":    "operator: {id: me, name: Sam}\nbrain: {mcp: [calendar]}\n",
		"bad server":        "operator: {id: me, name: Sam}\nmcp: {calendar: {type: http}}\n",
		"ability server":    "operator: {id: me, name: Sam}\nabilities: [{id: music, summary: x, example: y, mcp: [playhead]}]\n",
		"pulse not nats":    "operator: {id: me, name: Sam, pulse: {url: https://pulse.example.com, creds: '${PULSE_CREDS}', api: https://pulse.example.com}}\n",
		"pulse plain creds": "operator: {id: me, name: Sam, pulse: {url: 'tls://pulse.example.com:4222', creds: '-----BEGIN NATS USER JWT-----', api: https://pulse.example.com}}\n",
		"pulse no api":      "operator: {id: me, name: Sam, pulse: {url: 'tls://pulse.example.com:4222', creds: '${PULSE_CREDS}'}}\n",
	} {
		if _, err := setup.ReadFile(write(t, dir, name+".yaml", body)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestSeedAndLoad(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := setup.NewStores(db)
	if _, err := setup.Load(t.Context(), db); !errors.Is(err, setup.ErrNotSeeded) {
		t.Fatalf("empty database: %v", err)
	}
	d := setup.Default()
	d.Operators = []persona.Operator{operator()}
	var servers tools.Set
	if err := yaml.Unmarshal([]byte("calendar: {type: http, url: https://calendar.example.com/mcp, headers: {Authorization: \"Bearer ${CAL_TOKEN}\"}, deny: [delete_event]}"), &servers); err != nil {
		t.Fatal(err)
	}
	d.MCP, d.Brain.MCP = servers, []string{"calendar"}
	seeded, err := setup.Seed(t.Context(), st, d, "first.yaml")
	if err != nil || !seeded {
		t.Fatalf("seed: %v, %v", seeded, err)
	}
	other := setup.Default()
	other.Operators = []persona.Operator{{ID: "else", Name: "Someone Else"}}
	if seeded, err := setup.Seed(t.Context(), st, other, "second.yaml"); err != nil || seeded {
		t.Errorf("second seed: %v, %v; want it skipped", seeded, err)
	}
	got, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Brain, d.Brain) {
		t.Errorf("brain %+v, want %+v", got.Brain, d.Brain)
	}
	// The brain's list is stored on its servers (for: brain) and read back from them.
	if want := d.MCP.Allow(tools.ForBrain, d.Brain.MCP); !reflect.DeepEqual(got.MCP, want) {
		t.Errorf("mcp %+v, want %+v", got.MCP, want)
	}
	if got.Operators[0].ID != "me" || len(got.Catalog.Sources) != len(d.Catalog.Sources) || got.Base.ID != "base" ||
		!reflect.DeepEqual(got.Catalog.Settings, d.Catalog.Settings) || !reflect.DeepEqual(got.Catalog.Status, d.Catalog.Status) {
		t.Errorf("loaded setup differs: %+v", got.Catalog.Settings)
	}
	info, err := setup.Info(t.Context(), db)
	if err != nil || info.From != "first.yaml" || info.Hash == "" {
		t.Errorf("info %+v, %v", info, err)
	}

	if err := setup.Save(t.Context(), st, other, "second.yaml"); err != nil {
		t.Fatal(err)
	}
	got, err = setup.Load(t.Context(), db)
	if err != nil || got.Operators[0].ID != "else" || len(got.Operators) != 1 || len(got.MCP) != 0 {
		t.Errorf("after import: %+v %+v, %v", got.Operators, got.MCP, err)
	}
	// The prompts are stored once; an import with the same text adds no
	// version.
	if got.Prompts["front"] != "front@1" || got.Prompts["brain"] != "brain@1" || got.Catalog.Prompt != front.DefaultPrompt {
		t.Errorf("prompts %v", got.Prompts)
	}
	other.BrainPrompt = "Do the work."
	if err := setup.Save(t.Context(), st, other, "third.yaml"); err != nil {
		t.Fatal(err)
	}
	if got, err = setup.Load(t.Context(), db); err != nil || got.Prompts["brain"] != "brain@2" || got.BrainPrompt != "Do the work." {
		t.Errorf("after a new brain prompt: %v %q, %v", got.Prompts, got.BrainPrompt, err)
	}
}

func TestResourceWrites(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := setup.NewStores(db)
	d := setup.Default()
	d.Operators = []persona.Operator{operator()}
	if _, err := setup.Seed(t.Context(), st, d, "x.yaml"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	op, err := st.Config.Get(ctx, setup.KindOperator, "me")
	if err != nil || op.Revision != 1 {
		t.Fatalf("operator %+v, %v", op, err)
	}
	put := func(w config.Write) error {
		_, err := st.Config.Apply(ctx, "test", w)
		return err
	}
	// A write that breaks the setup is refused as a whole.
	if err := put(config.Write{Kind: setup.KindOperator, ID: "me", IfMatch: 1, Doc: json.RawMessage(`{"id":"me","name":"Sam","persona":"nobody"}`)}); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("unknown persona: %v", err)
	}
	if err := put(config.Write{Kind: setup.KindSource, ID: "telegram_call", Delete: true}); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("deleting a source the front settings name: %v", err)
	}
	// A stale revision is refused.
	if err := put(config.Write{Kind: setup.KindOperator, ID: "me", IfMatch: 7, Doc: op.Doc}); apperr.CodeOf(err) != apperr.CodePrecondition {
		t.Errorf("stale revision: %v", err)
	}
	if err := put(config.Write{Kind: setup.KindOperator, ID: "me", Create: true, Doc: op.Doc}); apperr.CodeOf(err) != apperr.CodeAlreadyExists {
		t.Errorf("create over an existing one: %v", err)
	}
	if err := put(config.Write{Kind: setup.KindOperator, ID: "bad id", Doc: op.Doc}); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("bad id: %v", err)
	}
	// A good write bumps the revision and shows in the loaded setup.
	o := operator()
	o.CallAs = "Sammy"
	rs, err := st.Config.Apply(ctx, "test", config.Write{Kind: setup.KindOperator, ID: "me", IfMatch: 1, Doc: mustJSON(t, o)})
	if err != nil || rs[0].Revision != 2 || rs[0].UpdatedBy != "test" {
		t.Fatalf("write %+v, %v", rs, err)
	}
	got, err := setup.Load(ctx, db)
	if err != nil || got.Operators[0].CallAs != "Sammy" {
		t.Errorf("loaded %+v, %v", got.Operators, err)
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStatusExpr(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{operator()}
	d.Catalog.Status[0].Expr = `states["car.driving"] == true ? "car" : nil`
	if err := d.Validate(); err != nil {
		t.Errorf("a good expression: %v", err)
	}
	d.Catalog.Status[0].Expr = `states[`
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "expr") {
		t.Errorf("a broken expression: %v", err)
	}
}

func TestPulseSettings(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../wisp.setup.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(b), "  # pulse: {", "  pulse: {", 1)
	path := filepath.Join(t.TempDir(), "setup.yaml")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := setup.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p := d.Operators[0].Pulse; p == nil || p.URL != "tls://pulse.example.com:4222" || p.Creds != "${PULSE_CREDS}" {
		t.Errorf("pulse %+v", p)
	}
}
