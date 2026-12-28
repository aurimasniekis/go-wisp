package live_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// clock is the retries' time: a test sees every wait asked for and ends it.
type clock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan wait
}

type wait struct {
	d  time.Duration
	ch chan time.Time
}

func newClock() *clock { return &clock{now: time.Unix(1e9, 0), waits: make(chan wait, 16)} }

func (c *clock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.waits <- wait{d, ch}
	return ch
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// next returns the next wait asked for.
func (c *clock) next(t *testing.T) wait {
	t.Helper()
	select {
	case w := <-c.waits:
		return w
	case <-time.After(10 * time.Second):
		t.Fatal("no retry is waiting")
		return wait{}
	}
}

// pass lets a wait's time go by.
func (c *clock) pass(w wait) {
	c.mu.Lock()
	c.now = c.now.Add(w.d)
	now := c.now
	c.mu.Unlock()
	w.ch <- now
}

type logs struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logs) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), s)
}

// fakeDocker puts a docker on PATH that runs script.
func fakeDocker(t *testing.T) (set func(script string), dir string) {
	t.Helper()
	dir = t.TempDir()
	set = func(script string) {
		t.Helper()
		tmp := filepath.Join(dir, "new")
		if err := os.WriteFile(tmp, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { //nolint:gosec // a test's own program
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "docker")); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return set, dir
}

const (
	dockerDown = `echo 'Cannot connect to the Docker daemon at unix:///run/docker.sock.' >&2; exit 1`
	dockerUp   = `echo 0123456789abcdef`
)

// dockerHung answers nothing, and says so in dir/hung.
func dockerHung(dir string) string { return "touch '" + dir + "/hung'; exec sleep 60" }

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waiting for " + what)
		}
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(what + " hangs")
	}
}

type startFunc = func(context.Context, setup.Data, assistant.Options) (*assistant.Assistant, error)

// realStart is assistant.Start with a scripted Front. It fails as a whole
// without Docker: what a failed start does is looked at with it, and the
// start of the Front alone in brainless_test.go.
func realStart(sess *script) startFunc {
	return func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		o.FrontAlone = false
		o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
		return assistant.Start(ctx, d, o)
	}
}

func startDB(t *testing.T, operators ...string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	d := setup.Default()
	d.Operators = nil
	for _, id := range operators {
		d.Operators = append(d.Operators, persona.Operator{ID: id, Name: "Sam Example"})
	}
	d.Brain.Image = "brain:test"
	if _, err := setup.Seed(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	return db
}

func apiKey(name string) string {
	if name == "ANTHROPIC_API_KEY" {
		return "test"
	}
	return ""
}

// Docker isn't up when wisp starts: the start is tried again with growing
// delays, logged once and then sparingly, and what the restart cut is
// answered once it starts.
func TestStartsWhenDockerComesUp(t *testing.T) {
	set, _ := fakeDocker(t)
	set(dockerDown)
	db := startDB(t, "me")
	at := time.Now().Add(-time.Minute)
	if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: "operator.message",
		Source: "telegram_chat", Data: map[string]any{"id": "tg-1", "text": "are you there?"}}); err != nil {
		t.Fatal(err)
	}
	c, out := newClock(), &logs{}
	started := make(chan struct{}, 1)
	sess := &script{answers: []string{`<reply to="telegram_chat" re="m1">I am.</reply>`}}
	m := live.New(live.Config{DB: db, Lookup: apiKey, Start: realStart(sess), After: c.After, Now: c.Now,
		Started: func() { started <- struct{}{} },
		Log:     slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelInfo}))})
	defer m.Close()
	g := &gateway{}
	m.AddGateway(g)
	err := m.Start(t.Context())
	if err == nil || !strings.Contains(err.Error(), "Cannot connect to the Docker daemon") {
		t.Fatalf("first failure: %v", err)
	}
	if p := m.Problems()["me"]; len(p) != 1 || !strings.Contains(p[0], "didn't start: ") || !strings.Contains(p[0], "Cannot connect") {
		t.Fatalf("problems: %q", p)
	}

	var delays []time.Duration
	var w wait
	for range 7 {
		w = c.next(t)
		delays = append(delays, w.d)
		if len(delays) < 7 {
			c.pass(w)
		}
	}
	s := time.Second
	if want := []time.Duration{3 * s, 6 * s, 12 * s, 24 * s, 48 * s, 60 * s, 60 * s}; !slices.Equal(delays, want) {
		t.Errorf("delays %v, want %v", delays, want)
	}
	if n := out.count("level=WARN"); n != 0 {
		t.Errorf("%d warnings in the first minutes", n)
	}
	for range 10 {
		c.pass(w)
		w = c.next(t)
	}
	if n := out.count("still doesn't start"); n != 1 {
		t.Errorf("%d warnings after ten more minutes, want 1", n)
	}

	set(dockerUp)
	c.pass(w)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("it didn't start")
	}
	if ops := m.Operators(); len(ops) != 1 || len(m.Problems()) != 0 {
		t.Fatalf("operators %v, problems %v", ops, m.Problems())
	}
	waitFor(t, "the cut message's answer", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.got) == 1
	})
}

// Docker hangs: a shutdown doesn't wait for the attempt under way, the first
// one or a retry.
func TestShutdownWhileDockerHangs(t *testing.T) {
	for name, retry := range map[string]bool{"first attempt": false, "retry": true} {
		t.Run(name, func(t *testing.T) {
			set, dir := fakeDocker(t)
			db := startDB(t, "me")
			c := newClock()
			m := live.New(live.Config{DB: db, Lookup: apiKey, Start: realStart(&script{}), After: c.After, Now: c.Now})
			returned := make(chan struct{})
			if retry {
				set(dockerDown)
				if err := m.Start(t.Context()); err == nil {
					t.Fatal("started")
				}
				close(returned)
				set(dockerHung(dir))
				c.pass(c.next(t))
			} else {
				set(dockerHung(dir))
				go func() { defer close(returned); _ = m.Start(context.Background()) }()
			}
			waitFor(t, "docker", func() bool { return exists(filepath.Join(dir, "hung")) })
			if !retry {
				// The health check reads this while docker hangs.
				within(t, "Problems", func() {
					if p := m.Problems()["me"]; len(p) != 1 || !strings.Contains(p[0], "still starting") {
						t.Errorf("problems %q", p)
					}
				})
			}
			within(t, "shutdown", func() {
				m.Interrupt()
				if err := m.Close(); err != nil {
					t.Error(err)
				}
				<-returned
			})
		})
	}
}

// A setup change during a wait, or during an attempt that hangs, replaces
// the pending retry; shutdown stops it.
func TestChangeReplacesRetry(t *testing.T) {
	for name, hung := range map[string]bool{"during a wait": false, "during an attempt": true} {
		t.Run(name, func(t *testing.T) {
			set, dir := fakeDocker(t)
			set(dockerDown)
			db := startDB(t, "me")
			c := newClock()
			var mu sync.Mutex
			starts := 0
			count := func() int { mu.Lock(); defer mu.Unlock(); return starts }
			real := realStart(&script{})
			m := live.New(live.Config{DB: db, Lookup: apiKey, After: c.After, Now: c.Now,
				Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
					mu.Lock()
					starts++
					mu.Unlock()
					return real(ctx, d, o)
				}})
			defer m.Close()
			if err := m.Start(t.Context()); err == nil {
				t.Fatal("started")
			}
			old := c.next(t)
			c.pass(old)
			old = c.next(t) // 6 s now
			if hung {
				set(dockerHung(dir))
				c.pass(old)
				waitFor(t, "docker", func() bool { return exists(filepath.Join(dir, "hung")) })
				set(dockerDown)
			}
			within(t, "the change", func() { m.Changed(t.Context()) })
			fresh := c.next(t)
			if fresh.d != 3*time.Second {
				t.Errorf("the new retry waits %v", fresh.d)
			}
			n := count()
			if !hung {
				c.pass(old) // nothing waits on it
			}
			set(dockerUp)
			c.pass(fresh)
			waitFor(t, "the start", func() bool { return len(m.Operators()) == 1 })
			if got := count(); got != n+1 {
				t.Errorf("%d attempts after the change, want 1", got-n)
			}
			within(t, "shutdown", func() { _ = m.Close() })
		})
	}
}

// Of two assistants, the one that fails is tried again alone, and the other
// keeps running as it is.
func TestOneOfTwoFails(t *testing.T) {
	db := startDB(t, "kim", "me")
	c := newClock()
	var mu sync.Mutex
	starts := map[string]int{}
	fail := true
	real := realStart(&script{})
	m := live.New(live.Config{DB: db, After: c.After, Now: c.Now,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			mu.Lock()
			starts[o.Operator]++
			bad := fail && o.Operator == "kim"
			mu.Unlock()
			if bad {
				return nil, errors.New("no brain yet")
			}
			o.Brain = false
			return real(ctx, d, o)
		}})
	defer m.Close()
	if err := m.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "operator kim") {
		t.Fatalf("start: %v", err)
	}
	w := c.next(t)
	c.pass(w)
	w = c.next(t)
	if ops := m.Operators(); len(ops) != 1 || ops[0].ID != "me" || len(m.Problems()["kim"]) != 1 {
		t.Fatalf("operators %v, problems %v", ops, m.Problems())
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	c.pass(w)
	waitFor(t, "kim", func() bool { return len(m.Operators()) == 2 })
	mu.Lock()
	defer mu.Unlock()
	if starts["me"] != 1 || starts["kim"] != 3 || len(m.Problems()) != 0 {
		t.Errorf("starts %v, problems %v", starts, m.Problems())
	}
}
