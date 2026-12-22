package worker

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
)

// TestMaxWorkers: at the limit a worker is refused, whoever asks and however
// idle the running ones are; one that ends makes room.
func TestMaxWorkers(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxWorkers = 2 })
	a, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "one"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.m.Start(t.Context(), Spec{Operator: "other", Thread: "t-2", Goal: "two"})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.SetStatus(a.ID, core.Status{State: core.StatusIdle})
	r.fake.SetStatus(b.ID, core.Status{State: core.StatusBlocked})
	refused := func() {
		t.Helper()
		_, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-3", Goal: "three"})
		var full *FullError
		if !errors.As(err, &full) || full.Running != 2 || full.Max != 2 {
			t.Fatalf("err = %v, want 2 of 2 running", err)
		}
	}
	refused()
	if n := len(r.m.List("")); n != 2 {
		t.Fatalf("%d workers after a refusal", n)
	}
	if _, err := r.m.Stop(t.Context(), a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-3", Goal: "three"}); err != nil {
		t.Fatalf("after one ended: %v", err)
	}
	refused()
}

// TestMaxWorkersFailedStart: a start that fails gives its place back.
func TestMaxWorkersFailedStart(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxWorkers = 1 })
	for range 3 {
		_, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "one", Files: []File{{Name: "a", Path: "/does/not/exist"}}})
		if full := (*FullError)(nil); err == nil || errors.As(err, &full) {
			t.Fatalf("err = %v, want the missing file", err)
		}
	}
	if _, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "one"}); err != nil {
		t.Fatal(err)
	}
}

// TestMaxWorkersTogether: starts at the same time don't pass the limit.
func TestMaxWorkersTogether(t *testing.T) {
	for limit, want := range map[int]int{3: 3, 0: 12} {
		r := newRig(t, func(c *Config) { c.MaxWorkers = limit })
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				_, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
				if full := (*FullError)(nil); err != nil && !errors.As(err, &full) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if n := len(r.m.List("")); n != want {
			t.Errorf("limit %d: %d workers run, want %d", limit, n, want)
		}
	}
}

func TestKillFirst(t *testing.T) {
	own, err := os.ReadFile("/proc/self/oom_score_adj")
	if err != nil {
		t.Skip("no OOM scores here")
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(own)))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	killFirst(cmd.Process.Pid)
	b, err := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/oom_score_adj")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(b)), strconv.Itoa(min(n+oomExtra, 1000)); got != want {
		t.Errorf("score = %s, want %s", got, want)
	}
}
