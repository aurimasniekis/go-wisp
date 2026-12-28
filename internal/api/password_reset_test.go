package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
)

// An administrator who resets a password chooses whether the account's API
// tokens are revoked with it. Its sessions end either way.
func TestPasswordResetAndTokens(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		body    map[string]any
		revokes bool
	}{
		{"left out", map[string]any{"password": "another horse battery"}, false},
		{"off", map[string]any{"password": "another horse battery", "revoke_tokens": false}, false},
		{"on", map[string]any{"password": "another horse battery", "revoke_tokens": true}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newServerWith(t, func(d *api.Deps) {
				log, err := auditlog.Open(t.Context(), d.DB, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				d.Audit = log
				api.SetAppStreamTimes(d, 20*time.Millisecond, 0, 0)
			})
			passwordAccount(t, c, "ada", "admin")
			account := passwordAccount(t, c, "sam", "operator", "me")
			admin, sam := signedInBrowser(t, c, "ada"), signedInBrowser(t, c, "sam")
			tok, err := c.sign.IssueToken(t.Context(), account, "phone", nil, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			phone := withToken(c, tok)
			s := phone.events("/app/me/events?cursor=0-0")
			s.untilReady()

			if st, p := admin.do("POST", "/accounts/sam/password", tt.body); st != http.StatusNoContent {
				t.Fatalf("reset: %d %v", st, p)
			}
			if st, _ := sam.do("GET", "/system", nil); st != http.StatusUnauthorized {
				t.Errorf("the session: %d", st)
			}
			st, _, _ := phone.do("GET", "/app", nil)
			if tt.revokes {
				s.end("unauthenticated")
				if st != http.StatusUnauthorized {
					t.Errorf("the token: %d", st)
				}
			} else {
				s.staysOpen(100 * time.Millisecond)
				if st != http.StatusOK {
					t.Errorf("the token: %d", st)
				}
			}

			_, l := admin.do("GET", "/audit?action=api.set-account-password", nil)
			items, _ := l["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("audit: %v", l)
			}
			details, _ := items[0].(map[string]any)["details"].(map[string]any)
			if n, ok := details["tokens_revoked"]; ok != tt.revokes || ok && n != float64(1) {
				t.Errorf("audited: %v", details)
			}
		})
	}
}
