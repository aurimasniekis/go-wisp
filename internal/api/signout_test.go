package api_test

import (
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/signin"
)

// A sign-out that can't be stored says so, leaves the browser signed in and
// is in the audit log.
func TestSignOutFails(t *testing.T) {
	t.Parallel()
	var log *auditlog.Log
	c := newServerSignIn(t, func(cfg *signin.Config) {
		var err error
		if log, err = auditlog.Open(t.Context(), cfg.DB, nil, nil); err != nil {
			t.Fatal(err)
		}
		cfg.Audit = log.Recorder()
	}, func(d *api.Deps) { d.Audit = log })
	passwordAccount(t, c, "ada", "admin")
	b := signedInBrowser(t, c, "ada")
	exec := func(q string) {
		t.Helper()
		if _, err := c.db.Write().ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER broken BEFORE UPDATE OF revoked_at ON auth_sessions BEGIN SELECT RAISE(ABORT, 'broken'); END`)
	if st, p := b.do("POST", "/auth/logout", nil); st != http.StatusInternalServerError {
		t.Fatalf("logout: %d %v", st, p)
	}
	if st, _ := b.do("GET", "/system", nil); st != http.StatusOK {
		t.Errorf("after a failed logout: %d", st)
	}
	_, l := b.do("GET", "/audit?action=logout", nil)
	items, _ := l["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("audit: %v", l)
	}
	ev, _ := items[0].(map[string]any)
	actor, _ := ev["actor"].(map[string]any)
	if ev["outcome"] != "failure" || ev["reason"] == nil || actor["name"] != "ada" {
		t.Errorf("audited: %v", ev)
	}
	exec(`DROP TRIGGER broken`)
	if st, _ := b.do("POST", "/auth/logout", nil); st != http.StatusNoContent {
		t.Errorf("logout again: %d", st)
	}
	if st, _ := b.do("GET", "/system", nil); st != http.StatusUnauthorized {
		t.Errorf("after the logout: %d", st)
	}
}
