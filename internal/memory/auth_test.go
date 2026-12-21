package memory_test

import (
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
	for _, tc := range []struct {
		name string
		auth settings.Auth
		want string
	}{
		{name: "stored token", auth: settings.Auth{OAuthToken: "oauth-secret"}, want: "oauth-secret"},
		{name: "no secret", want: "env-token"},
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
			svc, err := memory.New(memory.Config{DB: db, Auth: func() settings.Auth { return tc.auth },
				Options: []headless.Option{headless.WithBinary(fake.Path())}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Dream(t.Context(), "me", memory.Settings{Enabled: true}); err == nil {
				t.Fatal("want the fake's failure")
			}
			calls, err := fake.Calls()
			if err != nil || len(calls) == 0 {
				t.Fatalf("calls %d: %v", len(calls), err)
			}
			call := calls[len(calls)-1]
			if got, _ := call.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); got != tc.want {
				t.Errorf("CLAUDE_CODE_OAUTH_TOKEN = %q, want %q", got, tc.want)
			}
			if strings.Contains(strings.Join(call.Args, " "), "oauth-secret") {
				t.Error("the token is on the command line")
			}
		})
	}
}
