package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStartCoreRetry: a start that loses the core, which a dying one can
// cause, is tried once more, and only once.
func TestStartCoreRetry(t *testing.T) {
	const lost = `echo '{"error":{"kind":"unavailable","message":"lost the core"}}' >&2; exit 1`
	for name, tc := range map[string]struct {
		second string // what the second start and later ones do
		calls  int
		want   string // in the error
	}{
		"the second works": {`echo '{"core":{},"pid":0}'; exit 0`, 2, "dial"},
		"it stays lost":    {lost, 2, "lost the core"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			// A stand-in for the herdr-core binary that notes each start.
			hc := "#!/bin/sh\ncase \"$*\" in *'server start'*) ;; *) echo '{\"stopped\":true}'; exit 0;; esac\n" +
				"echo x >>'" + calls + "'\n" +
				"if [ \"$(wc -l <'" + calls + "')\" -eq 1 ]; then " + lost + "; fi\n" + tc.second + "\n"
			if err := os.WriteFile(filepath.Join(dir, "herdr-core"), []byte(hc), 0o700); err != nil { //nolint:gosec // a test script
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			run, err := runDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(run) })
			_, stop, err := startCore(t.Context(), dir, run)
			if err == nil {
				stop()
				t.Fatal("started without a core")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			b, err := os.ReadFile(calls) //nolint:gosec // the test's own file
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(b), "x"); n != tc.calls {
				t.Errorf("%d starts, want %d", n, tc.calls)
			}
		})
	}
}
