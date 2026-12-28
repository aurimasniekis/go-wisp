package api_test

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

const consolePassword = "correct horse battery"

// revokeTokens revokes every API token of an account, as a password reset that
// asks for it does.
func revokeTokens(t *testing.T, c *client, account string) {
	t.Helper()
	if _, err := c.sign.SetPassword(t.Context(), account, "$argon2id$x", "", true); err != nil {
		t.Fatal(err)
	}
}

// passwordAccount adds an account that signs in with consolePassword.
func passwordAccount(t *testing.T, c *client, name, role string, operators ...string) string {
	t.Helper()
	h, err := c.sign.Hasher.Hash(t.Context(), consolePassword)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := c.sign.Accounts.Create(t.Context(), name, name, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(t.Context(), acc.ID, role, operators); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(t.Context()); err != nil {
		t.Fatal(err)
	}
	return acc.ID
}

func signedInBrowser(t *testing.T, c *client, name string) *browser {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, c: c, http: &http.Client{Jar: jar}}
	if st, p := b.do("POST", "/auth/login", map[string]any{"username": name, "password": consolePassword}); st != http.StatusOK {
		t.Fatalf("sign-in: %d %v", st, p)
	}
	return b
}

func (b *browser) events(path string) *stream {
	b.t.Helper()
	return openStream(b.t, b.http, b.c.srv.URL+api.Prefix+path)
}

// closes waits until the server closes the stream; what it says before is
// passed over.
func (s *stream) closes() {
	s.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case _, ok := <-s.frames:
			if !ok {
				return
			}
		case <-timeout:
			s.t.Fatal("the stream is still open")
		}
	}
}

// staysOpen fails when the server closes the stream within d.
func (s *stream) staysOpen(d time.Duration) {
	s.t.Helper()
	timeout := time.After(d)
	for {
		select {
		case _, ok := <-s.frames:
			if !ok {
				s.t.Fatal("the stream was closed")
			}
		case <-timeout:
			return
		}
	}
}

// consoleStreams is a server with something behind every stream of the
// console, and the streams' paths.
func consoleStreams(t *testing.T) (*client, []string) {
	t.Helper()
	pg := playground.New(playground.Config{})
	t.Cleanup(func() { _ = pg.Close() })
	m, _ := newWorkers(t)
	c := newServerWith(t, func(d *api.Deps) {
		d.Playground, d.Workers = pg, m
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web")}
		api.SetAppStreamTimes(d, 20*time.Millisecond, 0, 0)
	})
	in, err := m.Start(t.Context(), worker.Spec{Operator: "me", Thread: "t-1", Goal: "fix the build"})
	if err != nil {
		t.Fatal(err)
	}
	opened(t, m, in.ID)
	return c, []string{"/watch?live=1", "/chat/me/stream", "/playground/me/events", "/workers/" + in.ID + "/recording/stream"}
}

// What ends a request's access ends the console's open streams, and refuses
// the browser that connects again.
func TestConsoleStreamsEndWithTheAccess(t *testing.T) {
	t.Parallel()
	exec := func(q string) func(*testing.T, *client, *browser, string) {
		return func(t *testing.T, c *client, _ *browser, account string) {
			t.Helper()
			if _, err := c.db.Write().ExecContext(t.Context(), q, account); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tt := range []struct {
		name  string
		end   func(t *testing.T, c *client, b *browser, account string)
		again int
		// scoped is for what only the streams about an operator look at.
		scoped bool
	}{
		{"sign-out", func(t *testing.T, _ *client, b *browser, _ string) {
			if st, p := b.do("POST", "/auth/logout", nil); st != http.StatusNoContent {
				t.Fatalf("logout: %d %v", st, p)
			}
		}, http.StatusUnauthorized, false},
		{"session revoked", func(t *testing.T, c *client, _ *browser, account string) {
			if _, err := c.sign.SetPassword(t.Context(), account, "$argon2id$x", "", false); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized, false},
		{"session expired", exec(`UPDATE auth_sessions SET expires_at = 1 WHERE user_id = ?`), http.StatusUnauthorized, false},
		{"account deleted", func(t *testing.T, c *client, _ *browser, account string) {
			if err := c.sign.DeleteAccount(t.Context(), account); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized, false},
		{"permission gone", func(t *testing.T, c *client, b *browser, account string) {
			exec(`UPDATE accounts SET role = 'none' WHERE id = ?`)(t, c, b, account)
			if err := c.sign.Grants(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, http.StatusForbidden, false},
		{"operator taken from the account", func(t *testing.T, c *client, _ *browser, account string) {
			if err := c.sign.Accounts.SetAccess(t.Context(), account, "operator", nil); err != nil {
				t.Fatal(err)
			}
		}, http.StatusNotFound, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, paths := consoleStreams(t)
			account := passwordAccount(t, c, "olive", "operator", "me")
			b := signedInBrowser(t, c, "olive")
			var open []*stream
			for _, p := range paths {
				s := b.events(p)
				if s.res.StatusCode != http.StatusOK {
					t.Fatalf("%s: %d", p, s.res.StatusCode)
				}
				open = append(open, s)
			}
			// Several checks pass over streams whose access holds.
			for _, s := range open {
				s.staysOpen(50 * time.Millisecond)
			}
			tt.end(t, c, b, account)
			for i, s := range open {
				if tt.scoped && strings.HasPrefix(paths[i], "/watch") {
					s.staysOpen(100 * time.Millisecond)
					continue
				}
				s.closes()
				if st := b.events(paths[i]).res.StatusCode; st != tt.again {
					t.Errorf("%s again: %d, want %d", paths[i], st, tt.again)
				}
			}
		})
	}

	t.Run("token revoked", func(t *testing.T) {
		t.Parallel()
		c, paths := consoleStreams(t)
		account, phone := operatorAccount(t, c, "olive", "", nil)
		var open []*stream
		for _, p := range paths {
			open = append(open, phone.events(p))
		}
		for _, s := range open {
			s.staysOpen(50 * time.Millisecond)
		}
		revokeTokens(t, c, account)
		for i, s := range open {
			s.closes()
			if st := phone.events(paths[i]).res.StatusCode; st != http.StatusUnauthorized {
				t.Errorf("%s again: %d", paths[i], st)
			}
		}
	})
}

// A session that signed in again in the page is a new one: a stream of the
// one before closes, and the browser that connects again is let in.
func TestConsoleStreamAfterSigningInAgain(t *testing.T) {
	t.Parallel()
	c, _ := consoleStreams(t)
	passwordAccount(t, c, "olive", "operator", "me")
	b := signedInBrowser(t, c, "olive")
	s := b.events("/chat/me/stream")
	if st, p := b.do("POST", "/auth/reauth", map[string]any{"password": consolePassword}); st != http.StatusOK {
		t.Fatalf("reauth: %d %v", st, p)
	}
	s.closes()
	again := b.events("/chat/me/stream")
	if again.res.StatusCode != http.StatusOK {
		t.Fatalf("again: %d", again.res.StatusCode)
	}
	again.staysOpen(100 * time.Millisecond)
}

// The app's stream names what ended it, for a session too.
func TestAppStreamEndsWithTheSession(t *testing.T) {
	t.Parallel()
	c, _, _ := appStreamServer(t, 20*time.Millisecond, 0, 0)
	passwordAccount(t, c, "olive", "operator", "me")
	b := signedInBrowser(t, c, "olive")
	s := b.events("/app/me/events?cursor=" + url.QueryEscape(string(applog.Cursor("0-0"))))
	s.untilReady()
	if st, _ := b.do("POST", "/auth/logout", nil); st != http.StatusNoContent {
		t.Fatalf("logout: %d", st)
	}
	s.end("unauthenticated")
}
