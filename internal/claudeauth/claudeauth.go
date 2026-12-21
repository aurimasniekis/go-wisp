// Package claudeauth gives the headless Claude Code runs on wisp's host (the
// Front and the dreams) the configured credential.
package claudeauth

import (
	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
)

// Options passes auth in claude's environment, never in its arguments, and
// removes an inherited credential of the other kind, which the CLI could
// prefer to it. The zero Auth changes nothing: claude uses its own
// environment and login.
func Options(auth settings.Auth) []headless.Option {
	switch {
	case auth.OAuthToken != "":
		return []headless.Option{headless.WithOAuthToken(auth.OAuthToken), headless.WithoutEnv("ANTHROPIC_API_KEY")}
	case auth.APIKey != "":
		return []headless.Option{headless.WithAPIKey(auth.APIKey), headless.WithoutEnv("CLAUDE_CODE_OAUTH_TOKEN")}
	}
	return nil
}
