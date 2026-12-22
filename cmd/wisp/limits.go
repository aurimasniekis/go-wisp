package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
)

// The defaults of the flags that bound the brain's containers.
const (
	EnvBrainMemory  = "WISP_BRAIN_MEMORY"
	EnvBrainCPUs    = "WISP_BRAIN_CPUS"
	EnvBrainPIDs    = "WISP_BRAIN_PIDS"
	EnvBrainNetwork = "WISP_BRAIN_NETWORK"
	EnvBrainTurns   = "WISP_BRAIN_PARALLEL_TURNS"
)

// limitFlags adds the flags that bound the brain's containers (docs/brain.md,
// "Sandbox"). Call the returned function after parsing, before any brain
// starts: it refuses an invalid value and applies the rest.
func limitFlags(fs *flag.FlagSet) func() error {
	var l assistant.ContainerLimits
	str := func(p *string, name, env, usage string) {
		fs.StringVar(p, name, os.Getenv(env), usage+" ("+env+")")
	}
	str(&l.Memory, "brain-memory", EnvBrainMemory, fmt.Sprintf("memory limit of a brain container, such as 512m or 4g (default %s)", assistant.DefaultBrainMemory))
	str(&l.CPUs, "brain-cpus", EnvBrainCPUs, fmt.Sprintf("CPUs a brain container may use, such as 1.5 (default %d, or fewer if this machine has fewer)", assistant.DefaultBrainCPUs))
	str(&l.PIDs, "brain-pids", EnvBrainPIDs, fmt.Sprintf("processes and threads a brain container may run (default %d)", assistant.DefaultBrainPIDs))
	str(&l.Turns, "brain-parallel-turns", EnvBrainTurns, fmt.Sprintf("brain turns that may run at once in a brain container; the others wait, 0 is no limit (default %d)", assistant.DefaultBrainTurns))
	str(&l.Network, "brain-network", EnvBrainNetwork, "Docker network of the brain containers; not host (default: Docker's default network)")
	return func() error {
		for _, f := range []struct {
			flag, env string
			only      assistant.ContainerLimits
		}{
			{"--brain-memory", EnvBrainMemory, assistant.ContainerLimits{Memory: l.Memory}},
			{"--brain-cpus", EnvBrainCPUs, assistant.ContainerLimits{CPUs: l.CPUs}},
			{"--brain-pids", EnvBrainPIDs, assistant.ContainerLimits{PIDs: l.PIDs}},
			{"--brain-parallel-turns", EnvBrainTurns, assistant.ContainerLimits{Turns: l.Turns}},
			{"--brain-network", EnvBrainNetwork, assistant.ContainerLimits{Network: l.Network}},
		} {
			if err := f.only.Check(); err != nil {
				return fmt.Errorf("%s (%s): %w", f.flag, f.env, err)
			}
		}
		return assistant.SetContainerLimits(l)
	}
}

// warnUnenforcedLimits warns once when the Docker daemon can't enforce the
// brain containers' memory or process limits. Without Docker it says nothing.
func warnUnenforcedLimits(ctx context.Context, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	missing, err := assistant.UnenforcedLimits(ctx)
	if err != nil {
		log.Debug("brain: container limits not checked", "err", err)
		return
	}
	if len(missing) > 0 {
		log.Warn("brain: the Docker daemon can't enforce container limits (no cgroups): brains run without them",
			"unenforced", strings.Join(missing, ", "))
	}
}
