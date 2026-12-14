package signin

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/keyring"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestValidateSSO(t *testing.T) {
	ok := SSOProvider{ID: "corp", Issuer: "https://login.example.com", ClientID: "wisp", ClientSecret: "${CORP_SECRET}"}
	if err := ValidateSSO([]SSOProvider{ok}, Settings{}); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]SSOProvider{
		"id":        {ID: "Corp!", Issuer: ok.Issuer, ClientID: "x"},
		"http":      {ID: "a", Issuer: "http://login.example.com", ClientID: "x"},
		"query":     {ID: "a", Issuer: "https://login.example.com/?x=1", ClientID: "x"},
		"client id": {ID: "a", Issuer: ok.Issuer},
		"secret":    {ID: "a", Issuer: ok.Issuer, ClientID: "x", ClientSecret: "plain-secret"},
	} {
		if err := ValidateSSO([]SSOProvider{p}, Settings{}); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "plain-secret") {
			t.Errorf("%s: the error shows the secret: %v", name, err)
		}
	}
	two := ok
	two.ID = "other"
	if err := ValidateSSO([]SSOProvider{ok, two}, Settings{}); err != nil {
		t.Errorf("two providers: %v", err)
	}
	if err := ValidateSSO([]SSOProvider{ok, ok}, Settings{}); err == nil {
		t.Error("a provider twice: no error")
	}
}

func newService(t *testing.T, sso *SSO, lookup map[string]string) *Service {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	kek := make([]byte, keyring.KEKSize)
	_, _ = rand.Read(kek)
	kr, err := secrets.OpenKeyring(ctx, db, kek)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(ctx, Config{DB: db, Keyring: kr, PublicURL: "https://wisp.example.com", Prefix: "/api/v1/auth",
		Lookup: func(n string) string { return lookup[n] }})
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.SSO = func(context.Context) (SSO, error) { return *sso, nil }
	return s
}

func me(t *testing.T, s *Service) []map[string]string {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://wisp.example.com/api/v1/auth/me", nil))
	var out struct {
		Providers []map[string]string `json:"providers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}
	return out.Providers
}

func TestSSOProviders(t *testing.T) {
	idp, idp2 := oidctest.New(t), oidctest.New(t)
	sso := &SSO{Providers: []SSOProvider{
		{ID: "corp", Label: "Corp", Issuer: idp.Issuer(), ClientID: idp.ClientID(), ClientSecret: "${CORP_SECRET}"},
		{ID: "home", Label: "Home", Issuer: idp2.Issuer(), ClientID: idp2.ClientID()},
	}, Settings: Settings{JIT: &JIT{EmailDomains: []string{"example.com"}}}}
	lookup := map[string]string{}
	s := newService(t, sso, lookup)
	s.oidcOpts = []oidc.Option{oidc.WithNetPolicy(idp.NetPolicy())}

	// The secret is not set: SSO stays off, and says why.
	if err := s.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := me(t, s); len(p) != 0 || !strings.Contains(s.SSOProblem(), "CORP_SECRET") {
		t.Fatalf("providers %v, problem %q", p, s.SSOProblem())
	}

	lookup["CORP_SECRET"] = idp.ClientSecret()
	if err := s.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := me(t, s); len(p) != 2 || p[0]["id"] != "corp" || p[0]["label"] != "Corp" || p[1]["id"] != "home" || s.SSOProblem() != "" {
		t.Fatalf("providers %v, problem %q", p, s.SSOProblem())
	}
	// Each provider gets its own redirect URI.
	for id, issuer := range map[string]string{"corp": idp.Issuer(), "home": idp2.Issuer()} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://wisp.example.com/api/v1/auth/sso/"+id+"/start", nil))
		if w.Code != http.StatusSeeOther {
			t.Fatalf("start %s: %d %s", id, w.Code, w.Body)
		}
		loc, err := url.Parse(w.Header().Get("Location"))
		if err != nil || !strings.HasPrefix(loc.String(), issuer) {
			t.Fatalf("start %s went to %q", id, w.Header().Get("Location"))
		}
		if got := loc.Query().Get("redirect_uri"); got != "https://wisp.example.com/api/v1/auth/sso/"+id+"/callback" {
			t.Fatalf("%s: redirect_uri %q", id, got)
		}
	}

	// Removing the providers turns SSO off again.
	sso.Providers = nil
	if err := s.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := me(t, s); len(p) != 0 {
		t.Fatalf("providers %v", p)
	}
}
