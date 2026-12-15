package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/health"
	"github.com/aurimasniekis/go-x/pubsub"

	"github.com/aurimasniekis/go-wisp/internal/mcpcheck"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// mcpEvery is how often the MCP servers are checked.
const mcpEvery = 5 * time.Minute

// keepMCP checks the MCP servers every mcpEvery, and soon after the setup or
// a secret changes.
func keepMCP(ctx context.Context, c *mcpcheck.Checker, bus *pubsub.Bus[changefeed.Change], log *slog.Logger) {
	sub := bus.Subscribe(64)
	defer sub.Close()
	go c.Run(ctx, mcpEvery)
	var settle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case ch := <-sub.C():
			if ch.Type == "secret" || ch.Type == setup.KindMCPServer || ch.Type == setup.KindSettings || ch.Type == setup.KindAbility || ch.Type == setup.KindOperator {
				settle = time.After(2 * time.Second)
			}
		case <-settle:
			settle = nil
			log.Debug("mcp: check after a change")
			c.Changed()
		}
	}
}

// mcpCheck is the MCP servers' health check: degraded while one that was
// checked can't be reached or misses a secret.
func mcpCheck(c *mcpcheck.Checker) health.Check {
	return health.Check{Name: "mcp", Func: func(context.Context) error {
		if err := c.Healthy(); err != nil {
			return health.Degrade("unreachable", err)
		}
		return nil
	}}
}
