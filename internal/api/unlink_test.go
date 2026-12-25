package api_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/signin"
)

// An administrator's unlink ends the account's sessions, but the one of an
// administrator unlinking their own identity, and says so when it cannot.
func TestAdminUnlink(t *testing.T) {
	t.Parallel()
	const password = "correct horse battery"
	setup := func(t *testing.T, mod ...func(*api.Deps)) (c *client, sso, pw, admin *browser, unlink string) {
		t.Helper()
		idp := oidctest.New(t)
		c = newServerSignIn(t, func(cfg *signin.Config) {
			cfg.SSO = func(context.Context) (signin.SSO, error) {
				return signin.SSO{Providers: []signin.SSOProvider{{ID: "corp", Issuer: idp.Issuer(), ClientID: idp.ClientID(), ClientSecret: "${CORP_SECRET}"}}}, nil
			}
			cfg.Lookup = func(string) string { return idp.ClientSecret() }
		}, func(d *api.Deps) {
			for _, f := range mod {
				f(d)
			}
		})
		ctx := t.Context()
		h, err := c.sign.Hasher.Hash(ctx, password)
		if err != nil {
			t.Fatal(err)
		}
		acc, err := c.sign.Accounts.Create(ctx, "sam", "Sam", h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.sign.Accounts.Create(ctx, "ada", "Ada", h); err != nil {
			t.Fatal(err)
		}
		if err := c.sign.Grants(ctx); err != nil {
			t.Fatal(err)
		}
		newBrowser := func() *browser {
			jar, _ := cookiejar.New(nil)
			return &browser{t: t, c: c, http: &http.Client{Jar: jar,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
		}
		signedIn := func(b *browser) {
			t.Helper()
			if _, me := b.do("GET", "/auth/me", nil); me["authenticated"] != true {
				t.Fatalf("not signed in: %v", me)
			}
		}
		// pw signs in with the password and links the provider's identity.
		pw = newBrowser()
		pw.do("POST", "/auth/login", map[string]any{"username": "sam", "password": password})
		signedIn(pw)
		st, link := pw.do("POST", "/auth/sso/corp/link", nil)
		if st != http.StatusOK {
			t.Fatalf("link: %d %v", st, link)
		}
		follow := func(b *browser, authURL string) {
			t.Helper()
			cb := idp.Authorize(t.Context(), authURL)
			res, err := b.http.Get(c.srv.URL + cb.RequestURI())
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			signedIn(b)
		}
		follow(pw, link["url"].(string))
		sso = newBrowser()
		res, err := sso.http.Get(c.srv.URL + "/api/v1/auth/sso/corp/start")
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		follow(sso, res.Header.Get("Location"))

		ids, err := c.sign.Accounts.AccountIdentities(ctx, acc.ID)
		if err != nil || len(ids) != 1 {
			t.Fatalf("identities: %v %v", ids, err)
		}
		unlink = "/accounts/sam/identities?" + url.Values{"issuer": {ids[0].Issuer}, "subject": {ids[0].Subject}}.Encode()
		admin = newBrowser()
		admin.do("POST", "/auth/login", map[string]any{"username": "ada", "password": password})
		signedIn(admin)
		return c, sso, pw, admin, unlink
	}
	status := func(b *browser) int {
		t.Helper()
		st, _ := b.do("GET", "/system", nil)
		return st
	}

	t.Run("another account", func(t *testing.T) {
		t.Parallel()
		_, sso, pw, admin, unlink := setup(t)
		if st, p := admin.do("DELETE", unlink, nil); st != http.StatusNoContent {
			t.Fatalf("unlink: %d %v", st, p)
		}
		if a, b := status(sso), status(pw); a != http.StatusUnauthorized || b != http.StatusUnauthorized {
			t.Errorf("sessions after the unlink: SSO %d, password %d", a, b)
		}
		if st := status(admin); st != http.StatusOK {
			t.Errorf("the administrator: %d", st)
		}
	})
	t.Run("own account", func(t *testing.T) {
		t.Parallel()
		_, sso, pw, _, unlink := setup(t)
		if st, p := sso.do("DELETE", unlink, nil); st != http.StatusNoContent {
			t.Fatalf("unlink: %d %v", st, p)
		}
		if a, b := status(sso), status(pw); a != http.StatusOK || b != http.StatusUnauthorized {
			t.Errorf("sessions after the unlink: the current one %d, the other %d", a, b)
		}
	})
	t.Run("the revocation has a time limit of its own", func(t *testing.T) {
		t.Parallel()
		var left atomic.Int64
		_, _, _, admin, unlink := setup(t, func(d *api.Deps) {
			api.SetRevokeHook(d, func(ctx context.Context) {
				if deadline, ok := ctx.Deadline(); ok {
					left.Store(int64(time.Until(deadline)))
				}
			})
		})
		if st, p := admin.do("DELETE", unlink, nil); st != http.StatusNoContent {
			t.Fatalf("unlink: %d %v", st, p)
		}
		if d := time.Duration(left.Load()); d <= 0 || d > 10*time.Second {
			t.Errorf("time left for the revocation: %v, want at most 10s", d)
		}
	})
	t.Run("sessions cannot be ended", func(t *testing.T) {
		t.Parallel()
		c, _, _, admin, unlink := setup(t)
		if _, err := c.db.Write().ExecContext(t.Context(),
			`CREATE TRIGGER keep_sessions BEFORE UPDATE OF revoked_at ON auth_sessions BEGIN SELECT RAISE(ABORT, 'broken'); END`); err != nil {
			t.Fatal(err)
		}
		st, p := admin.do("DELETE", unlink, nil)
		detail, _ := p["detail"].(string)
		if st != http.StatusInternalServerError || !strings.Contains(detail, "set a new password") || strings.Contains(detail, "broken") {
			t.Errorf("unlink: %d %v", st, p)
		}
	})
}
