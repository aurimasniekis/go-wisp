package assistant

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

// TestFrontCredential: the Front's claude, as Start sets it up, gets the
// configured credential in its environment, never in its arguments.
func TestFrontCredential(t *testing.T) {
	// The process environment stands for a developer's own credentials.
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-bearer")
	path := os.Getenv("PATH")
	broken := func(name string) SecretCheck {
		return func(n string) error {
			if n == name {
				return errors.New("wrong key")
			}
			return nil
		}
	}
	for _, tc := range []struct {
		name               string
		secrets            map[string]string
		check              SecretCheck
		bare               bool
		oauth, key, bearer string
		fails              string
	}{
		{name: "stored token", secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "oauth-secret"}, oauth: "oauth-secret"},
		{name: "stored key", secrets: map[string]string{"ANTHROPIC_API_KEY": "key-secret"}, key: "key-secret"},
		{name: "no secret", key: "env-key", bearer: "env-bearer"},
		{name: "bare", bare: true, secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "oauth-secret", "ANTHROPIC_API_KEY": "key-secret"}, key: "key-secret"},
		{name: "token does not open", check: broken("CLAUDE_CODE_OAUTH_TOKEN"), fails: "CLAUDE_CODE_OAUTH_TOKEN does not open"},
		{name: "key does not open", check: broken("ANTHROPIC_API_KEY"), fails: "ANTHROPIC_API_KEY does not open"},
		{name: "token works, key does not open", secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "oauth-secret"}, check: broken("ANTHROPIC_API_KEY"), oauth: "oauth-secret"},
		{name: "key works, token does not open", secrets: map[string]string{"ANTHROPIC_API_KEY": "key-secret"}, check: broken("CLAUDE_CODE_OAUTH_TOKEN"), fails: "CLAUDE_CODE_OAUTH_TOKEN does not open"},
		{name: "token not read", check: func(string) error { return fmt.Errorf("%w: %w", secrets.ErrRead, context.Canceled) }, fails: "CLAUDE_CODE_OAUTH_TOKEN could not be checked"},
		{name: "bare, key does not open", bare: true, check: broken("ANTHROPIC_API_KEY"), fails: "ANTHROPIC_API_KEY does not open"},
		{name: "bare ignores the token", bare: true, check: broken("CLAUDE_CODE_OAUTH_TOKEN"), key: "env-key", bearer: "env-bearer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := headlesstest.New(headlesstest.Script{headlesstest.Handshake(), headlesstest.Exit(1)})
			if err != nil {
				t.Fatal(err)
			}
			defer fake.Close()
			// Start runs "claude" from PATH.
			dir := t.TempDir()
			sh := "#!/bin/sh\nexec '" + fake.Path() + "' \"$@\"\n"
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(sh), 0o700); err != nil { //nolint:gosec // a test's program
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+path)
			d := setup.Default()
			d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
			d.Catalog.Settings.Bare = tc.bare
			a, err := Start(t.Context(), d, Options{Lookup: func(n string) string { return tc.secrets[n] }, SecretCheck: tc.check})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Close() }()
			// The turn fails with the fake: only what claude was given matters.
			_, err = a.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "m1", Source: "web_chat", Text: "hi"}}})
			calls, cerr := fake.Calls()
			if cerr != nil {
				t.Fatal(cerr)
			}
			if tc.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fails) || len(calls) != 0 {
					t.Fatalf("turn: %v, %d claude runs; want %q and none", err, len(calls), tc.fails)
				}
				return
			}
			if len(calls) == 0 {
				t.Fatalf("claude did not run: %v", err)
			}
			for _, call := range calls {
				for name, want := range map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": tc.oauth, "ANTHROPIC_API_KEY": tc.key, "ANTHROPIC_AUTH_TOKEN": tc.bearer} {
					if got, _ := call.Getenv(name); got != want {
						t.Errorf("%s = %q, want %q", name, got, want)
					}
				}
				for _, v := range tc.secrets {
					if strings.Contains(strings.Join(call.Args, " "), v) {
						t.Error("a secret is on the command line")
					}
				}
			}
		})
	}
}
