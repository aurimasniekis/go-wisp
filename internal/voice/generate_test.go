package voice_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	claudesettings "github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/voice"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

// TestWriterCredential: the stock-line writer's claude gets the configured
// credential in its environment, never in its arguments, and does not run
// when the credential can't be read.
func TestWriterCredential(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	for _, tc := range []struct {
		name       string
		auth       claudesettings.Auth
		err        error
		oauth, key string
	}{
		{name: "stored token", auth: claudesettings.Auth{OAuthToken: "oauth-secret"}, oauth: "oauth-secret"},
		{name: "no secret", key: "env-key"},
		{name: "secret does not open", err: errors.New("does not open")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := headlesstest.New(headlesstest.Script{headlesstest.Exit(1)})
			if err != nil {
				t.Fatal(err)
			}
			defer fake.Close()
			w := voice.ClaudeWriter("haiku", 1, func() (claudesettings.Auth, error) { return tc.auth, tc.err }, headless.WithBinary(fake.Path()))
			_, _, err = w(t.Context(), "write lines")
			if err == nil {
				t.Fatal("want an error")
			}
			calls, cerr := fake.Calls()
			if cerr != nil {
				t.Fatal(cerr)
			}
			if tc.err != nil {
				if !errors.Is(err, tc.err) || len(calls) != 0 {
					t.Fatalf("%v, %d claude runs", err, len(calls))
				}
				return
			}
			if len(calls) == 0 {
				t.Fatalf("claude did not run: %v", err)
			}
			call := calls[len(calls)-1]
			if got, _ := call.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); got != tc.oauth {
				t.Errorf("CLAUDE_CODE_OAUTH_TOKEN = %q, want %q", got, tc.oauth)
			}
			if got, _ := call.Getenv("ANTHROPIC_API_KEY"); got != tc.key {
				t.Errorf("ANTHROPIC_API_KEY = %q, want %q", got, tc.key)
			}
			if strings.Contains(strings.Join(call.Args, " "), "oauth-secret") {
				t.Error("the token is on the command line")
			}
		})
	}
}
