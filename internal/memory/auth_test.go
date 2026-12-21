package memory_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/memory"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

// TestDreamCredential: a dream's claude gets the configured credential in its
// environment, never in its arguments, and keeps its own without one.
func TestDreamCredential(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "env-token")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-bearer")
	for _, tc := range []struct {
		name               string
		auth               settings.Auth
		err                error
		oauth, key, bearer string
	}{
		{name: "stored token", auth: settings.Auth{OAuthToken: "oauth-secret"}, oauth: "oauth-secret"},
		{name: "stored key", auth: settings.Auth{APIKey: "key-secret"}, key: "key-secret"},
		{name: "no secret", oauth: "env-token", bearer: "env-bearer"},
		{name: "secret does not open", err: errors.New("does not open")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDB(t)
			w := &world{t: t, db: db, now: time.Now().Add(-time.Hour)}
			w.conv("c1", "me", false)
			w.item("me", "c1", "operator.message", map[string]any{"text": "My sister Ona's birthday is on 3 May."})
			// The fake exits without a report: only what it was given matters.
			fake, err := headlesstest.New(headlesstest.Script{headlesstest.Exit(1)})
			if err != nil {
				t.Fatal(err)
			}
			defer fake.Close()
			var asked int
			svc, err := memory.New(memory.Config{DB: db, Auth: func() (settings.Auth, error) { asked++; return tc.auth, tc.err },
				Options: []headless.Option{headless.WithBinary(fake.Path())}})
			if err != nil {
				t.Fatal(err)
			}
			// Checking whether a dream is due and reviewing need no credential.
			if _, err := svc.Due(t.Context(), "me", memory.Settings{Enabled: true}, time.UTC); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Dreamer("me", memory.Settings{Enabled: true}); err != nil {
				t.Fatal(err)
			}
			if asked != 0 {
				t.Fatalf("the credential was read %d times before a dream", asked)
			}
			if _, err := svc.Dream(t.Context(), "me", memory.Settings{Enabled: true}); err == nil {
				t.Fatal("want the fake's failure")
			}
			calls, err := fake.Calls()
			if err != nil {
				t.Fatal(err)
			}
			if tc.err != nil {
				if len(calls) != 0 {
					t.Fatalf("claude ran %d times without its credential", len(calls))
				}
				return
			}
			if len(calls) == 0 {
				t.Fatal("claude did not run")
			}
			call := calls[len(calls)-1]
			for name, want := range map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": tc.oauth, "ANTHROPIC_API_KEY": tc.key, "ANTHROPIC_AUTH_TOKEN": tc.bearer} {
				if got, _ := call.Getenv(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			if args := strings.Join(call.Args, " "); strings.Contains(args, "oauth-secret") || strings.Contains(args, "key-secret") {
				t.Error("a secret is on the command line")
			}
		})
	}
}
