package signin

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/token"
)

var appRead = rbac.Permission{Object: "app", Action: "read"}

// admitted sends r through Guard and returns it as the handler gets it.
func admitted(t *testing.T, s *Service, r *http.Request) *http.Request {
	t.Helper()
	var in *http.Request
	w := httptest.NewRecorder()
	s.Guard(func(*http.Request) rbac.Permission { return appRead })(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { in = r })).ServeHTTP(w, r)
	if in == nil {
		t.Fatalf("refused: %d %s", w.Code, w.Body)
	}
	return in
}

func withToken(t *testing.T, s *Service, account string) *http.Request {
	t.Helper()
	raw, err := s.IssueToken(t.Context(), account, "phone", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://wisp.example.com/", nil)
	r.Header.Set("Authorization", "Bearer "+raw)
	return admitted(t, s, r)
}

const testPassword = "correct horse battery"

func newAccount(t *testing.T, s *Service, name string) string {
	t.Helper()
	hash, err := s.Hasher.Hash(t.Context(), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := s.Accounts.Create(t.Context(), name, name, hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Grants(t.Context()); err != nil {
		t.Fatal(err)
	}
	return acc.ID
}

func signIn(t *testing.T, s *Service, name string) *ssoBrowser {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	b := &ssoBrowser{t: t, s: s, jar: jar}
	if w, _ := b.do(http.MethodPost, "/api/v1/auth/login", `{"username":"`+name+`","password":"`+testPassword+`"}`); w.Code != http.StatusOK {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	return b
}

func withSession(t *testing.T, s *Service, b *ssoBrowser) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "https://wisp.example.com/", nil)
	for _, c := range b.jar.Cookies(r.URL) {
		r.AddCookie(c)
	}
	return admitted(t, s, r)
}

// TestRecheckWritesNothing: an open stream's check of a token neither waits
// for the database's write lock nor records the token's use.
func TestRecheckWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newService(t, &SSO{}, nil)
	id := newAccount(t, s, "sam")
	r := withToken(t, s, id)
	// As if the use at the start had not been recorded.
	if _, err := s.cfg.DB.Write().ExecContext(ctx, `UPDATE auth_api_tokens SET last_used_at = 0`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.cfg.DB.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	checking, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	got, err := s.Recheck(r.WithContext(checking), appRead)
	if err != nil || got != id {
		t.Fatalf("recheck under a write lock: %q %v", got, err)
	}
	recs, err := s.tokens.List(ctx, token.Filter{OwnerID: id})
	if err != nil || len(recs) != 1 {
		t.Fatalf("tokens: %v %v", recs, err)
	}
	if !recs[0].LastUsedAt.IsZero() {
		t.Errorf("last use recorded: %v", recs[0].LastUsedAt)
	}
}

// TestRecheckRefuses: what would refuse a new request refuses an open one.
func TestRecheckRefuses(t *testing.T) {
	t.Parallel()
	exec := func(q string) func(*testing.T, *Service, string, *ssoBrowser) {
		return func(t *testing.T, s *Service, id string, _ *ssoBrowser) {
			t.Helper()
			if _, err := s.cfg.DB.Write().ExecContext(t.Context(), q, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	access := func(t *testing.T, s *Service, id string, _ *ssoBrowser) {
		t.Helper()
		if _, err := s.cfg.DB.Write().ExecContext(t.Context(), `UPDATE accounts SET role = 'none' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		if err := s.Grants(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	deleted := func(t *testing.T, s *Service, id string, _ *ssoBrowser) {
		t.Helper()
		if err := s.DeleteAccount(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name  string
		token bool
		do    func(*testing.T, *Service, string, *ssoBrowser)
		want  apperr.Code
	}{
		{"session signed out", false, func(t *testing.T, _ *Service, _ string, b *ssoBrowser) {
			if w, _ := b.do(http.MethodPost, "/api/v1/auth/logout", ""); w.Code != http.StatusNoContent {
				t.Fatalf("logout: %d %s", w.Code, w.Body)
			}
		}, apperr.CodeUnauthenticated},
		{"session ended by a password reset", false, func(t *testing.T, s *Service, id string, _ *ssoBrowser) {
			if _, err := s.SetPassword(t.Context(), id, "$argon2id$x", "", false); err != nil {
				t.Fatal(err)
			}
		}, apperr.CodeUnauthenticated},
		{"session expired", false, exec(`UPDATE auth_sessions SET expires_at = 1 WHERE user_id = ?`), apperr.CodeUnauthenticated},
		{"session's account deleted", false, deleted, apperr.CodeUnauthenticated},
		{"session's permission gone", false, access, apperr.CodeForbidden},
		{"token revoked", true, func(t *testing.T, s *Service, id string, _ *ssoBrowser) {
			if _, err := s.SetPassword(t.Context(), id, "$argon2id$x", "", true); err != nil {
				t.Fatal(err)
			}
		}, apperr.CodeUnauthenticated},
		{"token expired", true, exec(`UPDATE auth_api_tokens SET expires_at = 1 WHERE owner_id = ?`), apperr.CodeUnauthenticated},
		{"token used from outside its addresses", true, exec(`UPDATE auth_api_tokens SET cidrs = '198.51.100.0/24' WHERE owner_id = ?`), apperr.CodeUnauthenticated},
		{"token's scope narrowed", true, exec(`UPDATE auth_api_tokens SET scope = '{"permissions":[{"object":"other","action":"read"}]}' WHERE owner_id = ?`), apperr.CodeForbidden},
		{"token's account deleted", true, deleted, apperr.CodeUnauthenticated},
		{"token's permission gone", true, access, apperr.CodeForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newService(t, &SSO{}, nil)
			newAccount(t, s, "ada") // the last account can't be deleted
			id := newAccount(t, s, "sam")
			var b *ssoBrowser
			var r *http.Request
			if tt.token {
				r = withToken(t, s, id)
			} else {
				b = signIn(t, s, "sam")
				r = withSession(t, s, b)
			}
			if got, err := s.Recheck(r, appRead); err != nil || got != id {
				t.Fatalf("before: %q %v", got, err)
			}
			tt.do(t, s, id, b)
			if _, err := s.Recheck(r, appRead); apperr.CodeOf(err) != tt.want {
				t.Errorf("after: %v, want %s", err, tt.want)
			}
		})
	}
}
