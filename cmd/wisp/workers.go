package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// workerOpts are serve's worker flags.
type workerOpts struct {
	on  *bool
	max *string
}

// EnvMaxWorkers is the default of serve's --max-workers.
const EnvMaxWorkers = "WISP_MAX_WORKERS"

// limit is how many workers may run at once, 0 for no limit.
func (o *workerOpts) limit() (int, error) {
	if *o.max == "" {
		return worker.DefaultMaxWorkers, nil
	}
	n, err := strconv.Atoi(*o.max)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("--max-workers (%s): %q: want a whole number, 0 for no limit", EnvMaxWorkers, *o.max)
	}
	return n, nil
}

func workerFlags(fs *flag.FlagSet) *workerOpts {
	return &workerOpts{on: fs.Bool("workers", true, "give brain sessions workers: Claude Code in recorded herdr terminals (needs hc and herdr-core); their repositories and rules are the brain settings' workers section"),
		max: fs.String("max-workers", os.Getenv(EnvMaxWorkers), fmt.Sprintf("workers that may run at once, over all operators; a brain session is refused more, 0 is no limit (default %d) (%s)", worker.DefaultMaxWorkers, EnvMaxWorkers))}
}

// openWorkers starts the worker manager under dataDir, or returns nil
// (with a warning) when workers are off or cannot run here.
func openWorkers(ctx context.Context, o *workerOpts, conn *store.DB, dataDir string, access secretAccess, log *slog.Logger) (*worker.Manager, error) {
	if !*o.on {
		return nil, nil
	}
	limit, err := o.limit()
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	m, err := worker.Open(ctx, access.workers(worker.Config{Dir: dir, Hook: []string{self}, Rules: workerRules(conn, access.lookup, log), MaxWorkers: limit,
		Log: log.With("component", "workers")}))
	if err != nil {
		log.Warn("brain workers are off: they did not start", "err", err)
		return nil, nil
	}
	return m, nil
}

// workerRules reads the workers' repositories and rules from the brain
// settings, and their MCP servers (those for workers), on each start. A
// server that can't be given (a secret not set) is left out with a warning.
func workerRules(conn *store.DB, lookup assistant.Lookup, log *slog.Logger) func(ctx context.Context) (worker.Rules, error) {
	return func(ctx context.Context) (worker.Rules, error) {
		d, err := setup.FromResources(ctx, conn.Read())
		if err != nil {
			return worker.Rules{}, err
		}
		var names []string
		for _, name := range d.MCP.For(tools.ForWorkers) {
			if _, err := d.MCP.Profile([]string{name}, lookup); err != nil {
				log.Warn("workers: MCP server left out", "server", name, "err", err)
				continue
			}
			names = append(names, name)
		}
		servers, err := d.MCP.Profile(names, lookup)
		if err != nil {
			return worker.Rules{}, err
		}
		return worker.Rules{Allow: d.Brain.Workers.Allow, MCP: servers, Model: d.Brain.Workers.ModelOrDefault()}, nil
	}
}

// appWorkers is m for the iOS app's log: nil without one.
func appWorkers(m *worker.Manager) iosapp.Workers {
	if m == nil {
		return nil
	}
	return m
}

// brainWorkers is m for the brain: nil (no worker tools) without one.
func brainWorkers(m *worker.Manager) brain.Workers {
	if m == nil {
		return nil
	}
	return m
}
