package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// storedAccounts is every account, link, identity and API token with what may be used
// of it. Sessions and the last use of a token are left out.
func storedAccounts(t *testing.T, c *client) string {
	t.Helper()
	var out strings.Builder
	read := func(q string) {
		t.Helper()
		rows, err := c.db.Read().QueryContext(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`SELECT id || username || display_name || role || password_hash || totp_enabled || COALESCE(hex(totp_secret), '') FROM accounts ORDER BY id`,
		`SELECT account_id || issuer || subject FROM account_identities ORDER BY 1`,
		`SELECT id || owner_id || revoked_at FROM auth_api_tokens ORDER BY id`,
	} {
		read(q)
	}
	return out.String()
}

// meanwhile sends a request that has to wait for the database, makes change
// before it gets its turn, and returns the answer.
func meanwhile(t *testing.T, c *client, change string, args []any, request func() (int, map[string]any)) (int, map[string]any) {
	t.Helper()
	tx, err := c.db.Write().BeginTx(context.WithoutCancel(t.Context()), &sql.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	type answer struct {
		status int
		body   map[string]any
	}
	got := make(chan answer, 1)
	go func() {
		st, body := request()
		got <- answer{st, body}
	}()
	// The request is let in and comes to its write in this time. One that did
	// not is refused at the start instead, with the same answer.
	select {
	case a := <-got:
		t.Errorf("answered before the change: %d %v", a.status, a.body)
		return a.status, a.body
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := tx.ExecContext(t.Context(), change, args...); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	a := <-got
	return a.status, a.body
}

// A change is stored only when its caller is signed in, and may make it, at
// the moment it is stored.
func TestChangesNeedTheCallerWhenStored(t *testing.T) {
	t.Parallel()
	const (
		ended   = `UPDATE auth_sessions SET revoked_at = 1, revoke_reason = 'logout' WHERE user_id = ?`
		deleted = `DELETE FROM accounts WHERE id = ?`
		demoted = `UPDATE accounts SET role = 'operator' WHERE id = ?`
	)
	type request struct {
		name, method, path string
		body               any
	}
	own := []request{
		{"own password", "POST", "/auth/password", map[string]any{"current_password": consolePassword, "new_password": "another horse battery"}},
		{"own second factor", "POST", "/auth/2fa/enroll", nil},
		{"own token issued", "POST", "/auth/tokens", map[string]any{"name": "phone"}},
		{"own token revoked", "DELETE", "/auth/tokens/{token}", nil},
	}
	admin := []request{
		{"create", "POST", "/accounts", map[string]any{"username": "new"}},
		{"rename", "PATCH", "/accounts/sam", map[string]any{"display_name": "Other"}},
		{"password", "POST", "/accounts/sam/password", map[string]any{"password": "another horse battery"}},
		{"second factor", "POST", "/accounts/sam/reset-2fa", nil},
		{"access", "PUT", "/accounts/sam/access", map[string]any{"role": "operator", "operators": []string{"me"}}},
		{"unlink", "DELETE", "/accounts/sam/identities?issuer=https%3A%2F%2Fidp.example&subject=abc", nil},
		{"delete", "DELETE", "/accounts/sam", nil},
	}
	for _, tt := range []struct {
		name, change string
		requests     []request
		want         int
	}{
		{"signed out", ended, append(own, admin...), http.StatusUnauthorized},
		{"account deleted", deleted, append(own, admin...), http.StatusUnauthorized},
		{"no longer an administrator", demoted, admin, http.StatusForbidden},
	} {
		for _, req := range tt.requests {
			t.Run(tt.name+"/"+req.name, func(t *testing.T) {
				t.Parallel()
				c := newServer(t)
				ada := passwordAccount(t, c, "ada", "admin")
				sam := passwordAccount(t, c, "sam", "admin")
				if err := c.sign.Accounts.LinkIdentity(t.Context(), sam, "https://idp.example", "abc"); err != nil {
					t.Fatal(err)
				}
				b := signedInBrowser(t, c, "ada")
				_, issued := b.do("POST", "/auth/tokens", map[string]any{"name": "laptop"})
				info, _ := issued["info"].(map[string]any)
				id, _ := info["id"].(string)
				if id == "" {
					id, _ = issued["id"].(string)
				}
				if id == "" {
					t.Fatalf("token: %v", issued)
				}
				before := storedAccounts(t, c)
				st, p := meanwhile(t, c, tt.change, []any{ada}, func() (int, map[string]any) {
					return b.do(req.method, strings.ReplaceAll(req.path, "{token}", id), req.body)
				})
				if st != tt.want {
					t.Errorf("answer %d %v, want %d", st, p, tt.want)
				}
				after := storedAccounts(t, c)
				if tt.change != ended { // the change itself is on ada's line
					before, after = without(before, ada+"ada"), without(after, ada+"ada")
				}
				if after != before {
					t.Errorf("stored:\n%s\nwas:\n%s", after, before)
				}
			})
		}
	}
}

// without drops the lines that start with prefix.
func without(s, prefix string) string {
	var out []string
	for line := range strings.Lines(s) {
		if !strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "")
}
