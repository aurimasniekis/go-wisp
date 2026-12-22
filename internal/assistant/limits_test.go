package assistant

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// fakeDocker puts a docker on PATH that records the arguments of each call,
// and returns a function that reads them.
func fakeDocker(t *testing.T) func() []string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + log + "'\necho 0123456789abcdef\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil { //nolint:gosec // a test's own program
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return func() []string {
		b, err := os.ReadFile(log) //nolint:gosec // the test's own file
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
}

// TestContainerRunArgs checks the whole docker run command of a brain
// container, with the default limits and with each one set.
func TestContainerRunArgs(t *testing.T) {
	cpus := strconv.Itoa(min(2, runtime.NumCPU()))
	run := func(network []string, volume []string, memory, cpu, pids string) []string {
		return slices.Concat([]string{"run", "-d", "--rm", "--init"}, network, volume, []string{
			"--memory", memory, "--memory-swap", memory, "--cpus", cpu, "--pids-limit", pids,
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
			"--label", "wisp.brain.owner=limits-test", "brain:test", "sleep", "infinity",
		})
	}
	for name, tt := range map[string]struct {
		limits ContainerLimits
		volume string
		want   []string
	}{
		"defaults":    {want: run(nil, nil, "2g", cpus, "512")},
		"with volume": {volume: "work", want: run(nil, []string{"-v", "work:/work"}, "2g", cpus, "512")},
		"memory":      {limits: ContainerLimits{Memory: "768M"}, want: run(nil, nil, "768M", cpus, "512")},
		"cpus":        {limits: ContainerLimits{CPUs: "0.5"}, want: run(nil, nil, "2g", "0.5", "512")},
		"pids":        {limits: ContainerLimits{PIDs: "64"}, want: run(nil, nil, "2g", cpus, "64")},
		"network":     {limits: ContainerLimits{Network: "brains"}, want: run([]string{"--network", "brains"}, nil, "2g", cpus, "512")},
		"all": {limits: ContainerLimits{Memory: "4g", CPUs: "4", PIDs: "1000", Network: "none"}, volume: "work",
			want: run([]string{"--network", "none"}, []string{"-v", "work:/work"}, "4g", "4", "1000")},
	} {
		t.Run(name, func(t *testing.T) {
			calls := fakeDocker(t)
			SetContainerOwner("limits-test")
			t.Cleanup(func() { SetContainerOwner(""); _ = SetContainerLimits(ContainerLimits{}) })
			if err := SetContainerLimits(tt.limits); err != nil {
				t.Fatal(err)
			}
			d := setup.Data{Brain: brain.Settings{Image: "brain:test"}}
			lookup := func(string) string { return "test" }
			_, stop, err := startContainer(t.Context(), d, lookup, nil, tt.volume, nil)
			if err != nil {
				t.Fatal(err)
			}
			// The daemon is asked first, and each run has a label of its own.
			got := calls()
			probe := []string{"version", "--format", "{{.Server.Version}}"}
			if len(got) < len(probe) || !slices.Equal(got[:len(probe)], probe) {
				t.Fatalf("docker %q: no probe first", got)
			}
			got = got[len(probe):]
			// What an earlier run left is removed next (sweep_test.go).
			if len(got) > 0 && got[0] == "ps" {
				got = got[max(slices.Index(got, "run"), 0):]
			}
			if i := slices.IndexFunc(got, func(a string) bool { return strings.HasPrefix(a, startLabel+"=") }); i > 0 {
				got = slices.Delete(got, i-1, i+1)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("docker %q\nwant   %q", got, tt.want)
			}
			if err := stop(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestContainerLimitsCheck(t *testing.T) {
	valid := []ContainerLimits{
		{}, {Memory: "6m"}, {Memory: "6291456"}, {Memory: "1G"}, {CPUs: "0.01"}, {CPUs: "1.5"}, {PIDs: "1"}, {Turns: "0"}, {Turns: "12"},
		{Network: "bridge"}, {Network: "none"}, {Network: "brain_net-1.a"}, {Network: "hosts"},
	}
	for _, l := range valid {
		if err := l.Check(); err != nil {
			t.Errorf("%+v: %v", l, err)
		}
	}
	invalid := map[string][]ContainerLimits{
		"memory limit": {{Memory: "0"}, {Memory: "5m"}, {Memory: "-1"}, {Memory: "1.5g"}, {Memory: "2gb"}, {Memory: "lots"},
			{Memory: "9999999999g"}, {Memory: "99999999999999999999"}},
		"CPU limit":     {{CPUs: "0"}, {CPUs: "0.001"}, {CPUs: "-1"}, {CPUs: "two"}, {CPUs: "NaN"}, {CPUs: "Inf"}, {CPUs: "1e3"}, {CPUs: "1.0001"}},
		"process limit": {{PIDs: "0"}, {PIDs: "-1"}, {PIDs: "1.5"}, {PIDs: "many"}},
		"turn limit":    {{Turns: "-1"}, {Turns: "1.5"}, {Turns: "all"}},
		"brain network": {{Network: "host"}, {Network: "HOST"}, {Network: "container:other"}, {Network: "-x"}, {Network: "a b"}},
	}
	for want, list := range invalid {
		for _, l := range list {
			if err := l.Check(); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%+v: err = %v, want it to name the %s", l, err, want)
			}
			if err := SetContainerLimits(l); err == nil {
				t.Errorf("%+v was set", l)
			}
		}
	}
	for turns, want := range map[string]int{"": DefaultBrainTurns, "0": 0, "7": 7} {
		if got := (ContainerLimits{Turns: turns}).turns(); got != want {
			t.Errorf("turns %q = %d, want %d", turns, got, want)
		}
	}
	if got := containerLimits(); got != (ContainerLimits{}) {
		t.Errorf("an invalid limit was kept: %+v", got)
	}
}
