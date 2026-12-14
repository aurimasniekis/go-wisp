package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// workerOpts are serve's worker flags.
type workerOpts struct {
	on    *bool
	allow listFlag
	repos listFlag
}

func workerFlags(fs *flag.FlagSet) *workerOpts {
	o := &workerOpts{on: fs.Bool("workers", true, "give brain sessions workers: Claude Code in recorded herdr terminals (needs hc and herdr-core)")}
	fs.Var(&o.allow, "worker-allow", "a permission rule every worker gets, such as 'Bash(go test:*)' (repeatable); anything else outside its directory asks the operator")
	fs.Var(&o.repos, "worker-repo", "a repository workers may start in, as name=path (repeatable)")
	return o
}

// openWorkers starts the worker manager under dataDir, or returns nil
// (with a warning) when workers are off or cannot run here.
func openWorkers(ctx context.Context, o *workerOpts, dataDir string, lookup assistant.Lookup, log *slog.Logger) (*worker.Manager, error) {
	if !*o.on {
		return nil, nil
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
	repos := map[string]string{}
	for _, r := range o.repos {
		name, path, ok := strings.Cut(r, "=")
		if !ok || name == "" || path == "" {
			return nil, fmt.Errorf("--worker-repo %q: use name=path", r)
		}
		if repos[name], err = filepath.Abs(path); err != nil {
			return nil, err
		}
	}
	m, err := worker.Open(ctx, worker.Config{Dir: dir, Hook: []string{self}, Allow: o.allow, Repos: repos,
		Auth: func() (settings.Auth, error) { return assistant.Credential(lookup) }, Log: log.With("component", "workers")})
	if err != nil {
		log.Warn("brain workers are off: they did not start", "err", err)
		return nil, nil
	}
	return m, nil
}

// brainWorkers is m for the brain: nil (no worker tools) without one.
func brainWorkers(m *worker.Manager) brain.Workers {
	if m == nil {
		return nil
	}
	return m
}

// listFlag is a repeatable string flag.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }
