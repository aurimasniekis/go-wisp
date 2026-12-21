package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
)

// The defaults of the flags that bound the brain's containers.
const (
	EnvBrainMemory  = "WISP_BRAIN_MEMORY"
	EnvBrainCPUs    = "WISP_BRAIN_CPUS"
	EnvBrainPIDs    = "WISP_BRAIN_PIDS"
	EnvBrainNetwork = "WISP_BRAIN_NETWORK"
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
	str(&l.Network, "brain-network", EnvBrainNetwork, "Docker network of the brain containers; not host (default: Docker's default network)")
	return func() error {
		for _, f := range []struct {
			flag, env string
			only      assistant.ContainerLimits
		}{
			{"--brain-memory", EnvBrainMemory, assistant.ContainerLimits{Memory: l.Memory}},
			{"--brain-cpus", EnvBrainCPUs, assistant.ContainerLimits{CPUs: l.CPUs}},
			{"--brain-pids", EnvBrainPIDs, assistant.ContainerLimits{PIDs: l.PIDs}},
			{"--brain-network", EnvBrainNetwork, assistant.ContainerLimits{Network: l.Network}},
		} {
			if err := f.only.Check(); err != nil {
				return fmt.Errorf("%s (%s): %w", f.flag, f.env, err)
			}
		}
		return assistant.SetContainerLimits(l)
	}
}
