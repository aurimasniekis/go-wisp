package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/mcpcheck"
)

var errNoMCPCheck = apperr.New(apperr.CodeUnavailable, "MCP checks are not running")

func registerMCP(a huma.API, d *Deps) {
	huma.Register(a, op("get-mcp-health", http.MethodGet, "/health/mcp",
		"The MCP servers' last checks: whether wisp could connect, their tools, and what uses them", "System"),
		func(context.Context, *struct{}) (*body[[]mcpcheck.Result], error) {
			if d.MCP == nil {
				return nil, fail(errNoMCPCheck)
			}
			return &body[[]mcpcheck.Result]{d.MCP.Status()}, nil
		})
	huma.Register(a, op("check-mcp-server", http.MethodPost, "/config/mcp_server/{id}/check",
		"Check an MCP server now: connect with its secrets and list its tools (a stdio server's command runs on this host)", "Configuration"),
		func(ctx context.Context, in *struct {
			ID string `path:"id" doc:"The server's name"`
		}) (*body[mcpcheck.Result], error) {
			if d.MCP == nil {
				return nil, fail(errNoMCPCheck)
			}
			r, err := d.MCP.Check(ctx, in.ID)
			if errors.Is(err, mcpcheck.ErrNotFound) {
				return nil, fail(apperr.Wrap(apperr.CodeNotFound, err, "no MCP server %q", in.ID))
			}
			return &body[mcpcheck.Result]{r}, fail(err)
		})
}
