package assistant

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// The docker commands of a brain container's start and removal are bounded,
// and a failure carries Docker's own message.
func TestStartContainerBounds(t *testing.T) {
	probe, run, remove, create := probeTimeout, runTimeout, removeTimeout, createWait
	probeTimeout, runTimeout, removeTimeout, createWait = 500*time.Millisecond, 500*time.Millisecond, 3*time.Second, 200*time.Millisecond
	t.Cleanup(func() { probeTimeout, runTimeout, removeTimeout, createWait = probe, run, remove, create })
	d := setup.Default()
	d.Brain.Image = "brain:test"
	d.Brain.MCP = nil
	key := func(name string) string {
		if name == "ANTHROPIC_API_KEY" {
			return "test"
		}
		return ""
	}
	for name, tt := range map[string]struct {
		// each command's part of the script
		version, run, ps, rm string
		want                 string // of the start's error
		close                string // of the close's
		removed              bool   // the cut run's container is
	}{
		"daemon down": {version: "echo 'Cannot connect to the Docker daemon' >&2; exit 1", want: "Cannot connect to the Docker daemon"},
		"daemon hung": {version: "exec sleep 60", want: "docker didn't answer within"},
		"run refused": {run: "echo 'docker: no such image.' >&2; echo \"Run 'docker run --help' for more information\" >&2; exit 125",
			want: "exit status 125: docker: no such image."},
		"run hung": {run: "exec sleep 60", want: "didn't finish in time", removed: true},
		// Docker makes the container a moment after the run was cut.
		"made after the cut": {run: "exec sleep 60", want: "didn't finish in time", removed: true,
			ps: `[ -f "$0.looked" ] || { touch "$0.looked"; exit 0; }`},
		"remove hung": {rm: "exec sleep 5", close: "didn't remove the brain container"},
		"all answers": {},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\ncase $1 in\n" +
				"version) " + tt.version + " ;;\n" +
				"run) " + tt.run + "\n echo 0123456789abcdef ;;\n" +
				"ps) " + tt.ps + "\n echo fedcba9876543210 ;;\n" +
				"rm) echo \"$*\" >>'" + dir + "/removed'; " + tt.rm + " ;;\nesac\n"
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil { //nolint:gosec // a test's own program
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			began := time.Now()
			_, stop, err := startContainer(t.Context(), d, key, nil, "", slog.New(slog.DiscardHandler))
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("the start took %s", took)
			}
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "--help") {
					t.Fatalf("start: %v, want %q", err, tt.want)
				}
				removed, _ := os.ReadFile(filepath.Join(dir, "removed"))
				if got := strings.Contains(string(removed), "fedcba9876543210"); got != tt.removed {
					t.Errorf("removed %q", removed)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			began = time.Now()
			err = stop()
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("the close took %s", took)
			}
			if tt.close == "" && err != nil || tt.close != "" && (err == nil || !strings.Contains(err.Error(), tt.close)) {
				t.Errorf("close: %v, want %q", err, tt.close)
			}
		})
	}
}
