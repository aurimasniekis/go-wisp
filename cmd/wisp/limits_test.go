package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRefusesBadBrainLimits: an invalid limit stops serve and chat before
// they open anything, from the flag and from the environment.
func TestRefusesBadBrainLimits(t *testing.T) {
	for _, tt := range []struct{ flag, env, value string }{
		{"--brain-memory", EnvBrainMemory, "lots"},
		{"--brain-cpus", EnvBrainCPUs, "0"},
		{"--brain-pids", EnvBrainPIDs, "-1"},
		{"--brain-network", EnvBrainNetwork, "host"},
	} {
		for _, from := range []string{"flag", "environment"} {
			t.Run(tt.flag+" "+from, func(t *testing.T) {
				db := filepath.Join(t.TempDir(), "wisp.db")
				args := []string{"--db", db}
				if from == "flag" {
					args = append(args, tt.flag, tt.value)
				} else {
					t.Setenv(tt.env, tt.value)
				}
				for _, cmd := range []string{"serve", "chat"} {
					err := run(t.Context(), append([]string{cmd}, args...), strings.NewReader(""), io.Discard)
					if err == nil || !strings.Contains(err.Error(), tt.flag) || !strings.Contains(err.Error(), tt.env) {
						t.Errorf("%s: err = %v, want it to name %s and %s", cmd, err, tt.flag, tt.env)
					}
					if _, err := os.Stat(db); !os.IsNotExist(err) {
						t.Errorf("%s: the database was opened: %v", cmd, err)
					}
				}
			})
		}
	}
}
