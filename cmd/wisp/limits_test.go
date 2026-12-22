package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/setup"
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

// TestBrainLimitsReachTheContainer: valid flags, and the variables that give
// their defaults, are the options of the brain container's docker run.
func TestBrainLimitsReachTheContainer(t *testing.T) {
	values := []struct{ flag, env, option, value string }{
		{"--brain-memory", EnvBrainMemory, "--memory", "768m"},
		{"--brain-cpus", EnvBrainCPUs, "--cpus", "1.5"},
		{"--brain-pids", EnvBrainPIDs, "--pids-limit", "64"},
		{"--brain-network", EnvBrainNetwork, "--network", "brains"},
	}
	for _, from := range []string{"flag", "environment"} {
		t.Run(from, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "args")
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + calls + "'\necho 0123456789abcdef\n"
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil { //nolint:gosec // a test's own program
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			var args []string
			for _, v := range values {
				if from == "flag" {
					t.Setenv(v.env, "")
					args = append(args, v.flag, v.value)
				} else {
					t.Setenv(v.env, v.value)
				}
			}
			fs := flag.NewFlagSet("serve", flag.ContinueOnError)
			apply := limitFlags(fs)
			t.Cleanup(func() { _ = assistant.SetContainerLimits(assistant.ContainerLimits{}) })
			if err := fs.Parse(args); err != nil {
				t.Fatal(err)
			}
			if err := apply(); err != nil {
				t.Fatal(err)
			}
			_, stop, err := assistant.StartContainer(t.Context(), setup.Data{Brain: brain.Settings{Image: "brain:test"}},
				func(string) string { return "test" }, nil)
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(calls) //nolint:gosec // the test's own file
			if err != nil {
				t.Fatal(err)
			}
			run := "\n" + string(b)
			for _, v := range values {
				if !strings.Contains(run, "\n"+v.option+"\n"+v.value+"\n") {
					t.Errorf("docker run lacks %s %s:%s", v.option, v.value, run)
				}
			}
			if err := stop(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
