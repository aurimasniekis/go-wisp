package assistant

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// UnenforcedLimits asks the Docker daemon which of the brain containers'
// limits it can't enforce ("memory", "process"): a daemon without cgroups
// takes the options and limits nothing. It fails when Docker can't say.
func UnenforcedLimits(ctx context.Context) ([]string, error) {
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}} {{.MemoryLimit}} {{.PidsLimit}}").Output()
	if err != nil {
		return nil, fmt.Errorf("docker info: %w", err)
	}
	// Some clients exit 0 with an empty answer when the daemon is away.
	f := strings.Fields(string(out))
	if len(f) != 3 {
		return nil, fmt.Errorf("docker info: no answer from the daemon")
	}
	var missing []string
	if f[1] == "false" {
		missing = append(missing, "memory")
	}
	if f[2] == "false" {
		missing = append(missing, "process")
	}
	return missing, nil
}
