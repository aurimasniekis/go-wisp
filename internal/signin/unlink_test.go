package signin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
)

// ssoBrowser keeps one browser's cookies and CSRF token.
type ssoBrowser struct {
	t    *testing.T
	s    *Service
	jar  http.CookieJar
	csrf string
}

func (b *ssoBrowser) do(method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	b.t.Helper()
	u, err := url.Parse("https://wisp.example.com" + path)
	if err != nil {
		b.t.Fatal(err)
	}
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, u.String(), rd)
	r.Header.Set("Origin", "https://wisp.example.com")
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if b.csrf != "" {
		r.Header.Set("X-CSRF-Token", b.csrf)
	}
	for _, c := range b.jar.Cookies(u) {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	b.s.Handler().ServeHTTP(w, r)
	b.jar.SetCookies(u, w.Result().Cookies())
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if tok, ok := out["csrf_token"].(string); ok && tok != "" {
		b.csrf = tok
	}
	return w, out
}

func (b *ssoBrowser) signedIn() bool {
	b.t.Helper()
	_, me := b.do(http.MethodGet, "/api/v1/auth/me", "")
	return me["authenticated"] == true
}

// TestSSOLinkSignInUnlink: a linked identity signs in, and unlinking it ends
// the sessions it made, also after the provider was renamed.
func TestSSOLinkSignInUnlink(t *testing.T) {
	idp := oidctest.New(t)
	sso := &SSO{Providers: []SSOProvider{{ID: "a", Issuer: idp.Issuer(), ClientID: idp.ClientID(), ClientSecret: "${SECRET}"}}}
	s := newService(t, sso, map[string]string{"SECRET": idp.ClientSecret()})
	ctx := t.Context()
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	hash, err := s.Hasher.Hash(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	acc, err := s.Accounts.Create(ctx, "sam", "Sam", hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	newBrowser := func() *ssoBrowser {
		jar, _ := cookiejar.New(nil)
		return &ssoBrowser{t: t, s: s, jar: jar}
	}
	callback := func(b *ssoBrowser, authURL string) {
		t.Helper()
		cb := idp.Authorize(ctx, authURL)
		if w, _ := b.do(http.MethodGet, cb.RequestURI(), ""); w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "sso_error") {
			t.Fatalf("callback: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
		}
	}

	pw := newBrowser()
	pw.do(http.MethodPost, "/api/v1/auth/login", `{"username":"sam","password":"correct horse battery"}`)
	w, link := pw.do(http.MethodPost, "/api/v1/auth/sso/a/link", "")
	if w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body)
	}
	callback(pw, link["url"].(string))
	if ids, err := s.Accounts.AccountIdentities(ctx, acc.ID); err != nil || len(ids) != 1 || ids[0].Issuer != idp.Issuer() {
		t.Fatalf("identities after the link: %v %v", ids, err)
	}

	other := newBrowser()
	w, _ = other.do(http.MethodGet, "/api/v1/auth/sso/a/start", "")
	callback(other, w.Header().Get("Location"))
	if !other.signedIn() {
		t.Fatal("not signed in through SSO")
	}

	sso.Providers[0].ID = "b"
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if !other.signedIn() {
		t.Fatal("renaming the provider ended the session")
	}
	_, out := pw.do(http.MethodGet, "/api/v1/auth/identities", "")
	list, _ := out["identities"].([]any)
	if len(list) != 1 {
		t.Fatalf("identities: %v", out)
	}
	if w, _ := pw.do(http.MethodDelete, "/api/v1/auth/identities/"+list[0].(map[string]any)["id"].(string), ""); w.Code != http.StatusNoContent {
		t.Fatalf("unlink: %d %s", w.Code, w.Body)
	}
	if other.signedIn() {
		t.Error("the SSO session outlived the unlink")
	}
	if !pw.signedIn() {
		t.Error("the unlink ended the current session")
	}
	if ids, err := s.Accounts.AccountIdentities(ctx, acc.ID); err != nil || len(ids) != 0 {
		t.Errorf("identities after the unlink: %v %v", ids, err)
	}
}
