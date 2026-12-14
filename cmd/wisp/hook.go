package main

import (
	"context"
	"io"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

// hookCmd is the command a worker's Claude Code runs for its hooks (see
// internal/worker): it relays the hook's input to the serve process over
// the socket and token in the environment, and prints the answer. A
// permission request it cannot relay is denied.
func hookCmd(ctx context.Context, in io.Reader, out io.Writer) error {
	env, err := hooks.EnvFromOS()
	if err != nil {
		return err
	}
	return hooks.RunHook(ctx, env, in, out)
}
