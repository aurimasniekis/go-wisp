package terralink_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/terraform-provider-terralink/sdk/conformance"
	"github.com/aurimasniekis/terraform-provider-terralink/sdk/linktest"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/terralink"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func doc(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConformance(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	kek := make([]byte, keyring.KEKSize)
	_, _ = rand.Read(kek)
	kr, err := secrets.OpenKeyring(ctx, db, kek)
	if err != nil {
		t.Fatal(err)
	}
	f, err := terralink.New(terralink.Stores{Config: config.New(db, nil, setup.Checker()), Prompts: prompts.New(db, nil),
		Secrets: secrets.New(db, kr, nil), Kinds: setup.Kinds, Actor: api.Actor})
	if err != nil {
		t.Fatal(err)
	}
	sign, err := signin.New(ctx, signin.Config{DB: db, Keyring: kr, PublicURL: "http://127.0.0.1", Prefix: api.Prefix + "/auth"})
	if err != nil {
		t.Fatal(err)
	}
	acc, err := sign.Accounts.Create(ctx, "terraform", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	token, err := sign.IssueToken(ctx, acc.ID, "terraform", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	h, err := terralink.Handler(f, api.Prefix, sign.TokensOnly(signin.AreaPermission(api.Prefix)))
	if err != nil {
		t.Fatal(err)
	}

	fixtures := conformance.Fixtures{Resources: map[string]conformance.ResourceFixture{
		"ability": {
			Create: map[string]any{"id": "weather", "document": doc(t, map[string]any{"id": "weather", "summary": "the weather", "example": "will it rain"})},
			Update: map[string]any{"id": "weather", "document": doc(t, map[string]any{"id": "weather", "summary": "the weather forecast", "example": "will it rain"}), "position": 20},
		},
		"mcp_server": {
			Create: map[string]any{"id": "notes", "document": doc(t, map[string]any{"type": "http", "url": "https://notes.example.com/mcp"})},
			Update: map[string]any{"id": "notes", "document": doc(t, map[string]any{"type": "http", "url": "https://notes.example.com/mcp",
				"headers": map[string]any{"Authorization": "Bearer ${NOTES_TOKEN}"}, "deny": []string{"delete_note"}})},
		},
		"sso_provider": {
			Create: map[string]any{"id": "corp", "document": doc(t, map[string]any{"id": "corp", "issuer": "https://login.example.com",
				"client_id": "wisp", "client_secret": "${CORP_CLIENT_SECRET}"})},
			Update: map[string]any{"id": "corp", "document": doc(t, map[string]any{"id": "corp", "label": "Corp", "issuer": "https://login.example.com",
				"client_id": "wisp", "client_secret": "${CORP_CLIENT_SECRET}"})},
		},
		"operator": {
			Create: map[string]any{"id": "guest", "document": doc(t, map[string]any{"id": "guest", "name": "Guest Example"})},
			Update: map[string]any{"id": "guest", "document": doc(t, map[string]any{"id": "guest", "name": "Guest Example", "call_as": "Guest"})},
		},
		"secret": {
			Create: map[string]any{"id": "NOTES_TOKEN", "description": "notes", "value": "first-value", "value_version": 1},
			Update: map[string]any{"id": "NOTES_TOKEN", "description": "the notes app", "value": "second-value", "value_version": 2},
		},
	}}
	rep := linktest.Conformance(t, h, api.Prefix, f, fixtures, map[string]string{"Authorization": "Bearer " + token})
	passed := 0
	for _, r := range rep.Results {
		if r.Status == conformance.Pass {
			passed++
		}
	}
	if passed < 20 {
		t.Errorf("only %d checks passed; the fixtures may not be exercised", passed)
	}
	t.Logf("%d conformance checks passed", passed)

	// Discovery needs no token; lifecycle calls do.
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/.well-known/terralink", http.StatusOK},
		{http.MethodPost, "/terralink/v1/links/wisp/resources/ability/read", http.StatusUnauthorized},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, c.method, api.Prefix+c.path, strings.NewReader("{}")))
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}
}
