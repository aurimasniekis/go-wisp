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
//
// `wisp hook mcp <name>` is the worker's toolkit (an MCP server over stdio):
// it relays the MCP messages to the toolkit serve runs for the worker.
func hookCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	env, err := hooks.EnvFromOS()
	if err != nil {
		return err
	}
	if len(args) == 2 && args[0] == "mcp" {
		return hooks.RelayMCP(ctx, env, args[1], in, out)
	}
	return hooks.RunHook(ctx, env, in, out)
}
