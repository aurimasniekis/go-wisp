package claudeauth

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
)

// Once runs claude -p on this host for one answer, with no tools, no settings,
// no memory and at most maxUSD, and returns the answer and what it cost. auth
// returns the credential, read at each call; nil or a zero Auth leaves the CLI
// its own environment and login. extra are more options of the run.
func Once(ctx context.Context, model string, maxUSD float64, auth func() (settings.Auth, error), prompt string, extra ...headless.Option) (string, float64, error) {
	var cred settings.Auth
	if auth != nil {
		var err error
		if cred, err = auth(); err != nil {
			return "", 0, fmt.Errorf("%w: %w", ErrCredential, err)
		}
	}
	opts := []headless.Option{headless.WithModel(model),
		headless.WithTools(),
		headless.WithStrictMCPConfig(),
		headless.WithSettingSources(),
		headless.WithDisableSlashCommands(),
		headless.WithMaxBudgetUSD(maxUSD),
		headless.WithEnv("CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1")}
	res, err := headless.New().Run(ctx, prompt, append(append(opts, Options(cred)...), extra...)...)
	cost := 0.0
	if res != nil {
		cost = res.TotalCostUSD
	}
	if err != nil {
		return "", cost, Explain(err, MissingHost)
	}
	return res.Result, cost, nil
}
