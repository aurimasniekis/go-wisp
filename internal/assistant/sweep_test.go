package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// A wisp that came up without Docker removes what an earlier run left before
// its first brain container, and never once one of its own may be running.
func TestStaleContainersRemovedBeforeFirstStart(t *testing.T) {
	d := setup.Default()
	d.Brain.Image = "brain:test"
	d.Brain.MCP = nil
	key := func(name string) string {
		if name == "ANTHROPIC_API_KEY" {
			return "test"
		}
		return ""
	}
	dir := t.TempDir()
	script := "#!/bin/sh\ncd '" + dir + "'\necho \"$1\" >>calls\ncase $1 in\n" +
		"version) [ ! -f down ] ;;\n" +
		"run) echo 0123456789abcdef ;;\n" +
		"ps) echo fedcba9876543210 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil { //nolint:gosec // a test's own program
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	SetContainerOwner("sweep-test")
	t.Cleanup(func() { SetContainerOwner("") })
	calls := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		_ = os.Remove(filepath.Join(dir, "calls"))
		return strings.Join(strings.Fields(string(b)), " ")
	}
	start := func() error {
		_, _, err := startContainer(t.Context(), d, key, nil, "", nil)
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "down"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := start(); err == nil {
		t.Fatal("started without a daemon")
	}
	if got := calls(); got != "version" {
		t.Errorf("without a daemon: docker %s", got)
	}
	if err := os.Remove(filepath.Join(dir, "down")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"version ps rm run", "version run"} {
		if err := start(); err != nil {
			t.Fatal(err)
		}
		if got := calls(); got != want {
			t.Errorf("docker %s, want %s", got, want)
		}
	}
}

// A cleanup that fails is done again at the next start, and leaves alone what
// this process has started meanwhile.
func TestFailedCleanupRepeated(t *testing.T) {
	every := sweepEvery
	sweepEvery = 0
	t.Cleanup(func() { sweepEvery = every })
	d := setup.Default()
	d.Brain.Image = "brain:test"
	d.Brain.MCP = nil
	key := func(name string) string {
		if name == "ANTHROPIC_API_KEY" {
			return "test"
		}
		return ""
	}
	for name, fails := range map[string]string{"list": "ps", "remove": "rm"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			// ps lists one left container and each one run has made, with its
			// start label.
			scriptDocker(t, "cd '"+dir+"'\n"+
				"[ -f \"fail-$1\" ] && exit 1\n"+
				"case $1 in\n"+
				"run) for a; do case $a in wisp.brain.start=*) echo \"own ${a#*=}\" >>made ;; esac; done; echo 0123456789abcdef ;;\n"+
				"ps) echo 'fedcba9876543210 ' ; cat made 2>/dev/null ;;\n"+
				"rm) echo \"$*\" >>removed ;;\n"+
				"esac\n")
			SetContainerOwner("sweep-test")
			t.Cleanup(func() { SetContainerOwner("") })
			start := func() {
				t.Helper()
				if _, _, err := startContainer(t.Context(), d, key, nil, "", nil); err != nil {
					t.Fatal(err)
				}
			}
			removed := func() string {
				b, _ := os.ReadFile(filepath.Join(dir, "removed"))
				return strings.TrimSpace(string(b))
			}
			failing := filepath.Join(dir, "fail-"+fails)
			if err := os.WriteFile(failing, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			start()
			if err := os.Remove(failing); err != nil {
				t.Fatal(err)
			}
			// It runs beside the start.
			start()
			waitSweep(t)
			start()
			if got := removed(); got != "rm -f fedcba9876543210" {
				t.Errorf("removed %q, want the left container, once", got)
			}
		})
	}
}

// waitSweep waits until no cleanup runs.
func waitSweep(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		swept.Lock()
		running := swept.running
		swept.Unlock()
		if !running {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the cleanup still runs")
		}
	}
}

// A cleanup that hangs holds up one start, once: not those that start at the
// same time, and none after it has failed.
func TestHangingCleanup(t *testing.T) {
	d := setup.Default()
	d.Brain.Image = "brain:test"
	d.Brain.MCP = nil
	key := func(name string) string {
		if name == "ANTHROPIC_API_KEY" {
			return "test"
		}
		return ""
	}
	dir := t.TempDir()
	scriptDocker(t, "cd '"+dir+"'\n"+
		"case $1 in\n"+
		"run) echo 0123456789abcdef ;;\n"+
		"ps) echo ps >>listed; exec sleep 60 ;;\n"+
		"esac\n")
	listed := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "listed"))
		return len(strings.Fields(string(b)))
	}
	timeout, every := staleTimeout, sweepEvery
	staleTimeout = 3 * time.Second
	t.Cleanup(func() { staleTimeout, sweepEvery = timeout, every })
	SetContainerOwner("sweep-test")
	t.Cleanup(func() { SetContainerOwner("") })
	start := func() error {
		_, _, err := startContainer(t.Context(), d, key, nil, "", nil)
		return err
	}
	// quick starts three at once, which must not wait for the cleanup.
	quick := func(when string) {
		t.Helper()
		began := time.Now()
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if err := start(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if took := time.Since(began); took >= staleTimeout/2 {
			t.Errorf("%s: the starts took %s", when, took)
		}
	}
	first := make(chan error, 1)
	go func() { first <- start() }()
	for listed() == 0 {
		time.Sleep(time.Millisecond)
	}
	quick("while the first cleanup hangs")
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	quick("after it failed")
	if got := listed(); got != 1 {
		t.Errorf("listed %d times, want once until %s have passed", got, sweepEvery)
	}
	sweepEvery = 0
	quick("while it is repeated")
	waitSweep(t)
	if got := listed(); got != 2 {
		t.Errorf("listed %d times, want it repeated once", got)
	}
}
