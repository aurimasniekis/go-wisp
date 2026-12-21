package assistant

import (
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/front/claude"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

// TestFrontCredential: the Front's claude gets the configured credential in
// its environment, never in its arguments.
func TestFrontCredential(t *testing.T) {
	// The process environment stands for a developer's own credentials.
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	for _, tc := range []struct {
		name       string
		secrets    map[string]string
		bare       bool
		oauth, key string
	}{
		{name: "stored token", secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "oauth-secret"}, oauth: "oauth-secret"},
		{name: "stored key", secrets: map[string]string{"ANTHROPIC_API_KEY": "key-secret"}, key: "key-secret"},
		{name: "no secret", key: "env-key"},
		{name: "bare", bare: true, secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "oauth-secret", "ANTHROPIC_API_KEY": "key-secret"}, key: "key-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := headlesstest.New(headlesstest.Script{headlesstest.Handshake(), headlesstest.WaitEOF()})
			if err != nil {
				t.Fatal(err)
			}
			defer fake.Close()
			s, err := claude.Start(t.Context(), claude.Config{Bare: tc.bare, Options: []headless.Option{headless.WithBinary(fake.Path())},
				Auth: hostAuth(func(n string) string { return tc.secrets[n] }, tc.bare)}, "haiku", "be the assistant")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			calls, err := fake.Calls()
			if err != nil {
				t.Fatal(err)
			}
			call := calls[len(calls)-1]
			if got, _ := call.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); got != tc.oauth {
				t.Errorf("CLAUDE_CODE_OAUTH_TOKEN = %q, want %q", got, tc.oauth)
			}
			if got, _ := call.Getenv("ANTHROPIC_API_KEY"); got != tc.key {
				t.Errorf("ANTHROPIC_API_KEY = %q, want %q", got, tc.key)
			}
			for _, v := range tc.secrets {
				if strings.Contains(strings.Join(call.Args, " "), v) {
					t.Error("a secret is on the command line")
				}
			}
		})
	}
}
