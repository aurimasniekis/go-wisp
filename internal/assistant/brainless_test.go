package assistant_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// A daemon that is missing or refuses access, and a brain container that
// doesn't start, are told apart from other failures, and cost only the brain
// when the caller says so.
func TestStartWithoutDocker(t *testing.T) {
	const run = `case "$1" in version) echo 1 ;; run) echo 'pull access denied' >&2; exit 125 ;; esac`
	for name, c := range map[string]struct {
		script, says string
		want         error
	}{
		"missing":      {"", "", assistant.ErrDockerUnavailable},
		"refused":      {"echo 'permission denied while trying to connect to the Docker daemon socket' >&2; exit 1", "permission denied", assistant.ErrDockerUnavailable},
		"no container": {run, "pull access denied", assistant.ErrBrainContainer},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if c.script != "" {
				if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil { //nolint:gosec // a test's own program
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir)
			d := setup.Default()
			d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
			d.Brain.Image = "brain:test"
			o := assistant.Options{Operator: "me", Brain: true, Deliver: func(front.Output) {},
				Lookup: func(string) string { return "sk-test" }}
			_, err := assistant.Start(t.Context(), d, o)
			if !errors.Is(err, c.want) {
				t.Fatalf("err %v", err)
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("Docker's own error is missing: %v", err)
			}
			o.FrontAlone = true
			a, err := assistant.Start(t.Context(), d, o)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if a.Brain() != nil || !errors.Is(a.BrainDown, c.want) {
				t.Errorf("brain %v, down %v", a.Brain(), a.BrainDown)
			}
		})
	}
}
