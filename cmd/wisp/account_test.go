package main

import (
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
)

// TestAccountCommandEndsAccess: what a change on the command line leaves
// working, and what it says of it.
func TestAccountCommandEndsAccess(t *testing.T) {
	t.Setenv("WISP_KEK_FILE", "")
	t.Setenv("WISP_KEK", base64.StdEncoding.EncodeToString([]byte(upgradeKEK)))
	db := filepath.Join(t.TempDir(), "wisp.db")
	storetest.Seed(t, db)
	run := func(in string, args ...string) string {
		t.Helper()
		var out strings.Builder
		if err := accountCmd(t.Context(), append(args, "--db", db), strings.NewReader(in), &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	live := func() (n int) {
		t.Helper()
		conn, err := openDB(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.Read().QueryRowContext(t.Context(), `SELECT count(*) FROM auth_api_tokens WHERE revoked_at = 0`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const password = "correct horse battery\n"
	for _, name := range []string{"ada", "sam"} {
		run(password, "add", name, "--password-stdin")
		run("", "token", name, "--name", "phone")
	}
	if out := run(password, "passwd", "sam", "--password-stdin"); !strings.Contains(out, "API tokens still work") || live() != 2 {
		t.Errorf("passwd: %q, %d tokens left", out, live())
	}
	if out := run("", "reset-2fa", "sam"); !strings.Contains(out, "sessions ended") || live() != 2 {
		t.Errorf("reset-2fa: %q, %d tokens left", out, live())
	}
	if out := run(password, "passwd", "sam", "--password-stdin", "--revoke-tokens"); !strings.Contains(out, "API tokens were revoked (1)") || live() != 1 {
		t.Errorf("passwd --revoke-tokens: %q, %d tokens left", out, live())
	}
	run("", "token", "sam", "--name", "phone")
	if run("", "delete", "sam"); live() != 1 {
		t.Errorf("delete: %d tokens left", live())
	}
}
