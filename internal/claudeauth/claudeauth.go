// Package claudeauth gives the headless Claude Code runs on wisp's host (the
// Front, the dreams and the stock-line writer) the configured credential.
package claudeauth

import (
	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
)

// Options passes auth in claude's environment, never in its arguments, and
// removes the inherited credentials the CLI could prefer to it: the one of
// the other kind and ANTHROPIC_AUTH_TOKEN. The zero Auth changes nothing:
// claude uses its own environment and login.
func Options(auth settings.Auth) []headless.Option {
	switch {
	case auth.OAuthToken != "":
		return []headless.Option{headless.WithOAuthToken(auth.OAuthToken), headless.WithoutEnv("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN")}
	case auth.APIKey != "":
		return []headless.Option{headless.WithAPIKey(auth.APIKey), headless.WithoutEnv("CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN")}
	}
	return nil
}
