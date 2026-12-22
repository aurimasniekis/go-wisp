package assistant

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestUnenforcedLimits(t *testing.T) {
	for _, tt := range []struct {
		name, script string
		want         []string
		fails        bool
	}{
		{name: "enforced", script: "echo 29.0 true true"},
		{name: "no cgroups", script: "echo 29.0 false false", want: []string{"memory", "process"}},
		{name: "no process limit", script: "echo 29.0 true false", want: []string{"process"}},
		{name: "daemon away, exit 0", script: "echo ' false false'", fails: true},
		{name: "daemon away", script: "exit 1", fails: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+tt.script+"\n"), 0o700); err != nil { //nolint:gosec // a test's own program
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			got, err := UnenforcedLimits(t.Context())
			if (err != nil) != tt.fails || !slices.Equal(got, tt.want) {
				t.Errorf("got %q, %v; want %q, failing %v", got, err, tt.want, tt.fails)
			}
		})
	}
}
