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

// A daemon that is missing or refuses access is told apart from other
// failures, and costs only the brain when the caller says so.
func TestStartWithoutDocker(t *testing.T) {
	for name, script := range map[string]string{
		"missing": "",
		"refused": "echo 'permission denied while trying to connect to the Docker daemon socket' >&2; exit 1",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if script != "" {
				if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { //nolint:gosec // a test's own program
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
			if !errors.Is(err, assistant.ErrDockerUnavailable) {
				t.Fatalf("err %v", err)
			}
			if script != "" && !strings.Contains(err.Error(), "permission denied") {
				t.Errorf("Docker's own error is missing: %v", err)
			}
			o.FrontAlone = true
			a, err := assistant.Start(t.Context(), d, o)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if a.Brain() != nil || !errors.Is(a.BrainDown, assistant.ErrDockerUnavailable) {
				t.Errorf("brain %v, down %v", a.Brain(), a.BrainDown)
			}
		})
	}
}
