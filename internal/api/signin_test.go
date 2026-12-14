package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/api"
)

// browser is a cookie-carrying client that sends the CSRF token of the last
// session document, from the console's origin.
type browser struct {
	t    *testing.T
	c    *client
	http *http.Client
	csrf string
}

func (b *browser) do(method, path string, body any) (int, map[string]any) {
	b.t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req, _ := http.NewRequestWithContext(b.t.Context(), method, b.c.srv.URL+api.Prefix+path, r)
	req.Header.Set("Origin", "http://127.0.0.1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.csrf != "" {
		req.Header.Set("X-CSRF-Token", b.csrf)
	}
	res, err := b.http.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if tok, ok := out["csrf_token"].(string); ok && tok != "" {
		b.csrf = tok
	}
	return res.StatusCode, out
}

func TestSignIn(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	h, err := c.sign.Hasher.Hash(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.sign.Accounts.Create(ctx, "sam", "Sam", h); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, c: c, http: &http.Client{Jar: jar}}

	if st, me := b.do("GET", "/auth/me", nil); st != 200 || me["authenticated"] != false {
		t.Fatalf("me before sign-in: %d %v", st, me)
	}
	if st, _ := b.do("GET", "/system", nil); st != http.StatusUnauthorized {
		t.Errorf("the API without a session: %d", st)
	}
	if st, p := b.do("POST", "/auth/login", map[string]any{"username": "sam", "password": "wrong password"}); st != http.StatusUnauthorized || p["code"] != "invalid_credentials" {
		t.Errorf("a wrong password: %d %v", st, p)
	}
	if st, me := b.do("POST", "/auth/login", map[string]any{"username": "Sam", "password": "correct horse battery"}); st != 200 || me["authenticated"] != true {
		t.Fatalf("sign-in: %d %v", st, me)
	}
	if st, sys := b.do("GET", "/system", nil); st != 200 || sys["actor"] != "sam" {
		t.Errorf("the API with a session: %d %v", st, sys)
	}

	// Writes need the CSRF token; a fresh sign-in passes the step-up guard.
	csrf := b.csrf
	b.csrf = ""
	if st, _ := b.do("POST", "/accounts", map[string]any{"username": "kim", "password": "another long password"}); st != http.StatusForbidden {
		t.Errorf("a write without the CSRF token: %d", st)
	}
	b.csrf = csrf
	st, kim := b.do("POST", "/accounts", map[string]any{"username": "kim", "password": "another long password"})
	if st != 200 || kim["username"] != "kim" || kim["has_password"] != true {
		t.Fatalf("add an account: %d %v", st, kim)
	}
	if st, p := b.do("POST", "/accounts", map[string]any{"username": "lee", "password": "short"}); st != http.StatusUnprocessableEntity {
		t.Errorf("a short password: %d %v", st, p)
	}
	if st, l := b.do("GET", "/accounts", nil); st != 200 || len(l["items"].([]any)) != 3 {
		t.Errorf("accounts: %d %v", st, l)
	}

	// A token scoped to reading the configuration reads it and nothing else.
	acc, _ := c.sign.Accounts.Get(ctx, "sam")
	tok, err := c.sign.IssueToken(ctx, acc.ID, "read-only", []rbac.Permission{{Object: "config", Action: "read"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	ro := &client{t: t, srv: c.srv, db: c.db, token: tok}
	if st, _, _ := ro.do("GET", "/config/operator/me", nil); st != 200 {
		t.Errorf("a config:read token reading config: %d", st)
	}
	if st, _, _ := ro.do("GET", "/accounts", nil); st != http.StatusForbidden {
		t.Errorf("a config:read token listing accounts: %d", st)
	}

	// Deleting an account revokes its tokens.
	kimTok, err := c.sign.IssueToken(ctx, kim["id"].(string), "kim's", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	kc := &client{t: t, srv: c.srv, db: c.db, token: kimTok}
	if st, _, _ := kc.do("GET", "/system", nil); st != 200 {
		t.Errorf("kim's token: %d", st)
	}
	if st, p := b.do("DELETE", "/accounts/kim", nil); st != http.StatusNoContent {
		t.Errorf("delete kim: %d %v", st, p)
	}
	if st, _, _ := kc.do("GET", "/system", nil); st != http.StatusUnauthorized {
		t.Errorf("a deleted account's token: %d", st)
	}

	if st, _ := b.do("POST", "/auth/logout", nil); st != http.StatusNoContent {
		t.Errorf("sign out: %d", st)
	}
	if st, _ := b.do("GET", "/system", nil); st != http.StatusUnauthorized {
		t.Errorf("the API after signing out: %d", st)
	}
}

// An account another process adds (wisp account add) works without a restart.
func TestFollowAccounts(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	go c.sign.FollowAccounts(ctx, 10*time.Millisecond)
	acc, err := accounts.New(c.db).Create(ctx, "cli", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, acc.ID, "probe", []rbac.Permission{{Object: "system", Action: "read"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	cc := &client{t: t, srv: c.srv, db: c.db, token: tok}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _, _ := cc.do("GET", "/system", nil)
		if st == http.StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the new account's token is still refused: %d", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
