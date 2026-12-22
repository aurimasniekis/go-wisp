package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/hooks"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/term/recording"
)

type rig struct {
	t    *testing.T
	fake *coretest.Core
	m    *Manager
	mu   sync.Mutex
	evs  []Event
}

func newRig(t *testing.T, mod func(*Config)) *rig {
	t.Helper()
	fake := coretest.New(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Dir: dir, Hook: []string{"/usr/local/bin/wisp"}, Core: fake.Client(t.Context()),
		Allow: []string{"Bash(go test:*)"}, StopGrace: 10 * time.Millisecond,
		Auth: func() (settings.Auth, error) { return settings.Auth{APIKey: "sk-test"}, nil }}
	if mod != nil {
		mod(&cfg)
	}
	m, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &rig{t: t, fake: fake, m: m}
	m.Listen("op", func(ev Event) {
		r.mu.Lock()
		r.evs = append(r.evs, ev)
		r.mu.Unlock()
	})
	t.Cleanup(m.Close)
	return r
}

func (r *rig) waitEvent(kind string) Event {
	r.t.Helper()
	return r.waitEventFor(kind, 10*time.Second)
}

func (r *rig) waitEventFor(kind string, d time.Duration) Event {
	r.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		for _, ev := range r.evs {
			if ev.Kind == kind {
				r.mu.Unlock()
				return ev
			}
		}
		r.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatalf("no %s event", kind)
	return Event{}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStartRecordsAndFinishes(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "fix the tests"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !strings.HasPrefix(in.ID, "w-") || in.Session == "" || !in.Live() {
		t.Fatalf("info = %+v", in)
	}
	if want := filepath.Join(r.m.cfg.Dir, "work", "t-1", in.ID); in.Dir != want {
		t.Fatalf("dir = %q, want %q", in.Dir, want)
	}
	r.waitEvent(EventStarted)

	term, ok := r.fake.Terminal(in.ID)
	if !ok {
		t.Fatal("no terminal")
	}
	if term.Cols != DefaultCols || term.Rows != DefaultRows {
		t.Fatalf("size = %dx%d", term.Cols, term.Rows)
	}
	argv := strings.Join(term.Argv, " ")
	if !strings.Contains(argv, "-- fix the tests") || strings.Contains(argv, "sk-test") {
		t.Fatalf("argv = %q", argv)
	}
	if term.Labels["wisp.thread"] != "t-1" {
		t.Fatalf("labels = %v", term.Labels)
	}

	// The settings: auto mode, the rule allowed, the hook wired, the memory above left out.
	b, err := os.ReadFile(filepath.Join(r.m.cfg.Dir, "workers", in.ID, "config", "launch", "settings.json"))
	if err != nil {
		matches, _ := filepath.Glob(filepath.Join(r.m.cfg.Dir, "workers", in.ID, "config", "*", "*"))
		t.Fatalf("settings: %v (have %v)", err, matches)
	}
	s := string(b)
	for _, want := range []string{`"auto"`, `Bash(go test:*)`, `PermissionRequest`, `/usr/local/bin/wisp hook`, `claudeMdExcludes`} {
		if !strings.Contains(s, want) {
			t.Errorf("settings lack %s:\n%s", want, s)
		}
	}
	if user, err := os.ReadFile(filepath.Join(r.m.cfg.Dir, "workers", in.ID, "config", "settings.json")); err != nil || !strings.Contains(string(user), "skipAutoPermissionPrompt") {
		t.Errorf("the user settings don't skip the auto mode notice (%v):\n%s", err, user)
	}
	if strings.Contains(s, "sk-test") || strings.Contains(s, hooks.EnvToken) {
		t.Fatal("a secret is in the settings")
	}

	eventually(t, "the recorder to open", func() bool {
		res, err := recording.Read(os.DirFS(r.m.RecordingDir(in.ID)), 0)
		return err == nil && len(res.Records) > 0
	})
	r.fake.Output(in.ID, []byte("hello from claude\r\n"))
	r.fake.SetStatus(in.ID, core.Status{State: core.StatusIdle})
	r.fake.SetStatus(in.ID, core.Status{State: core.StatusWorking})
	code := 0
	r.fake.Finish(in.ID, core.TerminalEnd{Reason: core.ReasonExited, ExitCode: &code})
	ev := r.waitEvent(EventFinished)
	if ev.Worker.Live() || ev.Worker.Reason != "exited" || ev.Worker.ExitCode == nil {
		t.Fatalf("finished = %+v", ev.Worker)
	}

	// The recording has the output and the close.
	eventually(t, "the recording to close", func() bool {
		res, err := recording.Read(os.DirFS(r.m.RecordingDir(in.ID)), 0)
		if err != nil {
			return false
		}
		var out strings.Builder
		closed := false
		for _, rec := range res.Records {
			if rec.Kind == recording.KindOutput {
				out.Write(rec.Data)
			}
			closed = closed || rec.Kind == recording.KindClose
		}
		return closed && strings.Contains(out.String(), "hello from claude")
	})

	// The description is kept on disk.
	b, err = os.ReadFile(filepath.Join(r.m.cfg.Dir, "workers", in.ID, "worker.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved Info
	if err := json.Unmarshal(b, &saved); err != nil || saved.Ended == nil || saved.Goal != "fix the tests" {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	if _, err := r.m.Screen(t.Context(), in.ID, 0); err != ErrFinished {
		t.Fatalf("Screen after the end: %v", err)
	}
}

func TestPermissionAllowAlways(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "make deploy"}})
	type result struct {
		out hooks.HookOutput
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := r.m.permission(t.Context(), in.ID, hooks.HookInput{ToolName: "Bash",
			ToolInput: json.RawMessage(`{"command":"make deploy"}`), Raw: raw})
		done <- result{out, err}
	}()
	ev := r.waitEvent(EventPermission)
	if ev.Permission == nil || ev.Permission.Summary != "Bash: make deploy" {
		t.Fatalf("permission = %+v", ev.Permission)
	}
	got, _ := r.m.Get(in.ID)
	if len(got.Pending) != 1 {
		t.Fatalf("pending = %+v", got.Pending)
	}
	if err := r.m.Decide(in.ID, "nope", true, false); err != ErrNoPerm {
		t.Fatalf("Decide unknown: %v", err)
	}
	if err := r.m.Decide(in.ID, ev.Permission.ID, true, true); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	s := string(res.out.HookSpecific)
	if !strings.Contains(s, `"allow"`) || !strings.Contains(s, `"addRules"`) || !strings.Contains(s, `make deploy`) {
		t.Fatalf("answer = %s", s)
	}
	dec := r.waitEvent(EventDecided)
	if !dec.Allowed {
		t.Fatal("not allowed")
	}
	got, _ = r.m.Get(in.ID)
	if len(got.Pending) != 0 || len(got.Rules) != 2 || got.Rules[1] != "Bash(make deploy)" {
		t.Fatalf("after = %+v", got)
	}
}

func TestPermissionTimesOutToDeny(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	out, err := r.m.permission(ctx, in.ID, hooks.HookInput{ToolName: "WebFetch", ToolInput: json.RawMessage(`{"url":"https://example.com"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out.HookSpecific); !strings.Contains(s, `"deny"`) || !strings.Contains(s, "nobody answered") {
		t.Fatalf("answer = %s", s)
	}
	got, _ := r.m.Get(in.ID)
	if len(got.Pending) != 0 {
		t.Fatalf("pending = %+v", got.Pending)
	}
	// A request for an unknown worker is denied at once.
	out, _ = r.m.permission(t.Context(), "w-nope", hooks.HookInput{ToolName: "Bash"})
	if !strings.Contains(string(out.HookSpecific), `"deny"`) {
		t.Fatalf("unknown = %s", out.HookSpecific)
	}
}

// TestPermissionBusy: a request's time stands still while its session is busy,
// starts again after that, and has an end whatever the session does.
func TestPermissionBusy(t *testing.T) {
	const wait = 100 * time.Millisecond
	r := newRig(t, func(c *Config) { c.PermissionTimeout = wait })
	if got := r.m.hooks.PermissionTimeout; got != DefaultPermissionLimit {
		t.Fatalf("the hook waits %s", got)
	}
	var busy atomic.Bool
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go",
		Busy: func(string, string) bool { return busy.Load() }})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(ctx context.Context) <-chan string {
		done := make(chan string, 1)
		go func() {
			out, _ := r.m.permission(ctx, in.ID, hooks.HookInput{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"make"}`)})
			done <- string(out.HookSpecific)
		}()
		return done
	}
	still := func(done <-chan string) {
		t.Helper()
		select {
		case s := <-done:
			t.Fatalf("answered while busy: %s", s)
		case <-time.After(4 * wait):
		}
	}

	busy.Store(true)
	done := ask(t.Context())
	still(done)
	got, _ := r.m.Get(in.ID)
	if len(got.Pending) != 1 {
		t.Fatalf("pending = %+v", got.Pending)
	}
	if err := r.m.Decide(in.ID, got.Pending[0].ID, true, false); err != nil {
		t.Fatal(err)
	}
	if s := <-done; !strings.Contains(s, `"allow"`) {
		t.Fatalf("answer = %s", s)
	}

	done = ask(t.Context())
	still(done)
	free := time.Now()
	busy.Store(false)
	if s := <-done; !strings.Contains(s, `"deny"`) || !strings.Contains(s, "nobody answered") {
		t.Fatalf("answer = %s", s)
	}
	if d := time.Since(free); d < wait*8/10 {
		t.Errorf("denied %s after the session was busy, want %s", d, wait)
	}

	busy.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	if s := <-ask(ctx); !strings.Contains(s, `"deny"`) {
		t.Fatalf("at the limit = %s", s)
	}
	if got, _ := r.m.Get(in.ID); len(got.Pending) != 0 {
		t.Fatalf("pending = %+v", got.Pending)
	}
}

func TestSendScreenStop(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.SetScreen(in.ID, "> ready")
	txt, err := r.m.Screen(t.Context(), in.ID, 0)
	if err != nil || !strings.Contains(txt, "ready") {
		t.Fatalf("Screen = %q, %v", txt, err)
	}
	r.fake.SetStatus(in.ID, core.Status{State: core.StatusIdle})
	if err := r.m.Send(t.Context(), in.ID, "also update the docs"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	eventually(t, "the message", func() bool {
		for _, s := range r.fake.Sent(in.ID) {
			if strings.Contains(s.Text, "also update the docs") {
				return true
			}
		}
		return false
	})
	if _, err := r.m.Stop(t.Context(), "w-nope"); err != ErrNotFound {
		t.Fatalf("Stop unknown: %v", err)
	}
	stopped, err := r.m.Stop(t.Context(), in.ID)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if stopped.Live() || stopped.Reason != "stopped" {
		t.Fatalf("stopped = %+v", stopped)
	}
	if err := r.m.Send(t.Context(), in.ID, "x"); err != ErrFinished {
		t.Fatalf("Send after stop: %v", err)
	}
}

func TestReopenMarksLost(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	r := newRig(t, func(c *Config) { c.Dir = dir })
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crash: the description says it still runs.
	live := in
	live.Ended = nil
	r.m.save(live)
	m2, err := Open(t.Context(), Config{Dir: dir, Hook: []string{"/bin/wisp"}, Core: coretest.New(t).Client(t.Context())})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	got, err := m2.Get(in.ID)
	if err != nil || got.Live() || got.Reason != "lost" {
		t.Fatalf("reopened = %+v, %v", got, err)
	}
	if l := m2.List("op"); len(l) != 1 || len(m2.List("other")) != 0 {
		t.Fatalf("List = %+v", l)
	}
}

// TestFreshDirAndRules: a worker starts in a fresh empty directory, with the
// configured rules and those the brain settings add, each once.
func TestFreshDirAndRules(t *testing.T) {
	r := newRig(t, func(c *Config) {
		c.Allow = []string{"Bash(go test:*)"}
		c.Rules = func(context.Context) (Rules, error) {
			return Rules{Allow: []string{"Bash(go test:*)", "Bash(make:*)"}}, nil
		}
	})
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if ents, err := os.ReadDir(in.Dir); err != nil || len(ents) != 0 {
		t.Fatalf("not a fresh empty directory: %v %v", ents, err)
	}
	if !slices.Equal(in.Rules, []string{"Bash(go test:*)", "Bash(make:*)"}) {
		t.Errorf("rules %q, want both, once", in.Rules)
	}
}

// TestWorkerMCP: the servers for workers are in the worker's settings, their
// tools allowed but the denied ones, their secrets staged, not in the plain
// environment.
func TestWorkerMCP(t *testing.T) {
	servers := settings.Profile{
		MCP:       settings.MCPConfig{Servers: map[string]settings.MCPServer{"notes": {Type: settings.TransportHTTP, URL: "https://notes.example.com/mcp", Headers: map[string]string{"Authorization": "Bearer ${NOTES_TOKEN}"}}}},
		SecretEnv: settings.Secrets{"NOTES_TOKEN": "notes-secret"},
		Session:   &settings.Settings{Permissions: &settings.Permissions{Deny: []settings.PermissionRule{"mcp__notes__delete_note"}}},
	}
	r := newRig(t, func(c *Config) {
		c.Rules = func(context.Context) (Rules, error) { return Rules{MCP: servers, Model: "claude-opus-5-5"}, nil }
	})
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(in.Rules, "mcp__notes") {
		t.Errorf("rules %q lack the server", in.Rules)
	}
	r.m.hooks.Unregister(in.ID)
	launch, _, err := r.m.launch(in.ID, in.Dir, nil, servers, "claude-opus-5-5", "")
	if err != nil {
		t.Fatal(err)
	}
	if launch.SecretEnv["NOTES_TOKEN"] != "notes-secret" || launch.Env["NOTES_TOKEN"] != "" {
		t.Error("the server's secret is not staged, or is in the plain environment")
	}
	var found, denied, model bool
	_ = filepath.WalkDir(filepath.Join(r.m.cfg.Dir, "workers", in.ID), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := os.ReadFile(path)
		found = found || strings.Contains(string(b), "notes.example.com")
		denied = denied || strings.Contains(string(b), "mcp__notes__delete_note")
		model = model || strings.Contains(string(b), `"claude-opus-5-5"`)
		if strings.Contains(string(b), "notes-secret") {
			t.Errorf("%s holds the secret value", path)
		}
		return nil
	})
	if !found && !strings.Contains(strings.Join(launch.Args, " "), "notes.example.com") {
		t.Error("the server is in neither the settings nor the arguments")
	}
	if !denied {
		t.Error("the deny rule is not in the settings")
	}
	if !model && !strings.Contains(strings.Join(launch.Args, " "), "claude-opus-5-5") {
		t.Error("the rules' model is in neither the settings nor the arguments")
	}
}

// TestHookRelay sends a permission request the way `wisp hook` does: over
// the hooks socket with the worker's own token from its launch secrets.
func TestHookRelay(t *testing.T) {
	r := newRig(t, nil)
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	// Launch it again to see its launch secrets: the registration is renewed.
	r.m.hooks.Unregister(in.ID)
	launch, _, err := r.m.launch(in.ID, in.Dir, nil, settings.Profile{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	env, err := hooks.EnvFromLookup(func(k string) (string, bool) { v, ok := launch.SecretEnv[k]; return v, ok })
	if err != nil {
		t.Fatalf("launch secrets lack the hook env: %v", err)
	}
	if _, ok := launch.Env[hooks.EnvToken]; ok {
		t.Fatal("the hook token is in the plain environment")
	}
	go func() {
		ev := r.waitEvent(EventPermission)
		_ = r.m.Decide(in.ID, ev.Permission.ID, false, false)
	}()
	req := `{"hook_event_name":"PermissionRequest","session_id":"s","cwd":"/x","tool_name":"Bash","tool_input":{"command":"rm -rf /"}}`
	var out strings.Builder
	if err := hooks.RunHook(t.Context(), env, strings.NewReader(req), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"deny"`) || !strings.Contains(out.String(), "operator said no") {
		t.Fatalf("answer = %s", out.String())
	}
}

// TestPermissionDeniedSaysWhy: a request wisp denies itself says why, in the
// event and the log: its time ran out, it reached the limit, or the hook that
// asked was cut. One that was decided says nothing.
func TestPermissionDeniedSaysWhy(t *testing.T) {
	var logs lockedBuffer
	r := newRig(t, func(c *Config) {
		c.PermissionTimeout = 200 * time.Millisecond
		c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	})
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	// The hook asks over the socket, as `wisp hook` does.
	r.m.hooks.Unregister(in.ID)
	launch, _, err := r.m.launch(in.ID, in.Dir, nil, settings.Profile{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	env, err := hooks.EnvFromLookup(func(k string) (string, bool) { v, ok := launch.SecretEnv[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	decided := func(n int) Event {
		t.Helper()
		var evs []Event
		eventually(t, "the decision", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			evs = evs[:0]
			for _, ev := range r.evs {
				if ev.Kind == EventDecided {
					evs = append(evs, ev)
				}
			}
			return len(evs) >= n
		})
		return evs[n-1]
	}
	ask := func(ctx context.Context) {
		go func() {
			req := `{"hook_event_name":"PermissionRequest","session_id":"s","cwd":"/x","tool_name":"Bash","tool_input":{"command":"make"}}`
			_ = hooks.RunHook(ctx, env, strings.NewReader(req), io.Discard)
		}()
	}
	pending := func() string {
		t.Helper()
		var id string
		eventually(t, "the request", func() bool {
			got, _ := r.m.Get(in.ID)
			if len(got.Pending) == 1 {
				id = got.Pending[0].ID
			}
			return id != ""
		})
		return id
	}

	ask(t.Context())
	if err := r.m.Decide(in.ID, pending(), false, false); err != nil {
		t.Fatal(err)
	}
	if ev := decided(1); ev.Why != "" || ev.Cut {
		t.Errorf("decided: why = %q, cut = %v", ev.Why, ev.Cut)
	}

	ask(t.Context())
	if ev := decided(2); ev.Why != "nobody answered in time" || ev.Cut {
		t.Errorf("out of time: why = %q, cut = %v", ev.Why, ev.Cut)
	}

	ctx, cancel := context.WithCancel(t.Context())
	ask(ctx)
	pending()
	cancel()
	if ev := decided(3); !strings.Contains(ev.Why, "hook was cut") || !ev.Cut || ev.Allowed {
		t.Errorf("cut: why = %q, cut = %v", ev.Why, ev.Cut)
	}

	ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	// As the hooks server ends it at Config.PermissionLimit.
	if _, err := r.m.permission(ctx, in.ID, hooks.HookInput{ToolName: "Bash"}); err != nil {
		t.Fatal(err)
	}
	if ev := decided(4); !strings.Contains(ev.Why, "the longest a request waits") || ev.Cut {
		t.Errorf("at the limit: why = %q, cut = %v", ev.Why, ev.Cut)
	}

	for _, want := range []string{"nobody answered in time", "hook was cut", "the longest a request waits"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, logs.String())
		}
	}
}

// lockedBuffer is a log's writer.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestForget deletes a finished worker of a pruned thread, with its files,
// and leaves live workers and other threads alone.
func TestForget(t *testing.T) {
	r := newRig(t, nil)
	done, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-old", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	live, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-old", Goal: "still going"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-new", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{done.ID, other.ID} {
		if _, err := r.m.Stop(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	n, err := r.m.Forget([]string{"t-old"})
	if err != nil || n != 1 {
		t.Fatalf("forgot %d, %v", n, err)
	}
	if _, err := r.m.Get(done.ID); err != ErrNotFound {
		t.Errorf("the forgotten worker: %v", err)
	}
	for _, p := range []string{done.Dir, filepath.Join(r.m.cfg.Dir, "workers", done.ID), r.m.RecordingDir(done.ID)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", p, err)
		}
	}
	for _, id := range []string{live.ID, other.ID} {
		if _, err := r.m.Get(id); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
	if _, err := os.Stat(other.Dir); err != nil {
		t.Errorf("another thread's directory: %v", err)
	}
}

// TestTakeover: a person types into the terminal; the brain cannot send
// meanwhile; a handback lets it again; the worker's end releases it.
func TestTakeover(t *testing.T) {
	r := newRig(t, nil)
	ctx := t.Context()
	in, err := r.m.Start(ctx, Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.m.Input(in.ID, "sam", "x"); err != ErrNotTaken {
		t.Fatalf("input before a takeover: %v", err)
	}
	got, err := r.m.TakeOver(ctx, in.ID, "sam")
	if err != nil || got.TakenBy != "sam" {
		t.Fatalf("takeover: %+v %v", got, err)
	}
	r.waitEvent(EventTakeover)
	if _, err := r.m.TakeOver(ctx, in.ID, "kim"); err != ErrTakenOver {
		t.Errorf("a second takeover: %v", err)
	}
	if err := r.m.Send(ctx, in.ID, "next step"); err != ErrTakenOver {
		t.Errorf("the brain sending while taken over: %v", err)
	}
	if err := r.m.Input(in.ID, "kim", "x"); err != ErrNotTaken {
		t.Errorf("input by someone else: %v", err)
	}
	if err := r.m.Input(in.ID, "sam", "ls\r"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the typed input", func() bool {
		typed, _ := r.fake.Typed(in.ID)
		return strings.Contains(string(typed), "ls\r")
	})
	back, err := r.m.HandBack(in.ID, "sam")
	if err != nil || back.TakenBy != "" {
		t.Fatalf("handback: %+v %v", back, err)
	}
	r.waitEvent(EventHandback)
	if err := r.m.Send(ctx, in.ID, "next step"); errors.Is(err, ErrTakenOver) {
		t.Errorf("send after the handback: %v", err)
	}
	// The end of the worker releases a takeover.
	if _, err := r.m.TakeOver(ctx, in.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	stopped, err := r.m.Stop(ctx, in.ID)
	if err != nil || stopped.TakenBy != "" {
		t.Fatalf("stopped while taken over: %+v %v", stopped, err)
	}
}

func TestStartWithFiles(t *testing.T) {
	r := newRig(t, nil)
	src := filepath.Join(t.TempDir(), "stored")
	if err := os.WriteFile(src, []byte("%PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "sum it", Files: []File{{Name: "../invoice.pdf", Path: src}}})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(in.Dir, "attachments", "invoice.pdf")); err != nil || string(b) != "%PDF" {
		t.Fatalf("given file: %q %v", b, err)
	}
	if _, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "x", Files: []File{{Name: "a", Path: filepath.Join(t.TempDir(), "missing")}}}); err == nil {
		t.Fatal("a missing file: no error")
	}
}

// TestAncestorMemory: the memory files above a worker's folder are listed
// for claudeMdExcludes, its own are not.
func TestAncestorMemory(t *testing.T) {
	got := ancestorMemory("/srv/data/workers/w1/work")
	for _, want := range []string{"/srv/data/workers/w1/CLAUDE.md", "/srv/CLAUDE.md", "/CLAUDE.md", "/srv/.claude/rules/**"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q misses %s", got, want)
		}
	}
	if slices.Contains(got, "/srv/data/workers/w1/work/CLAUDE.md") {
		t.Error("the worker's own CLAUDE.md is excluded")
	}
}

// TestToolkit: a worker gets its toolkit (relayed by the hook binary) and
// the guide naming it; a report's files must be files in its folder.
func TestToolkit(t *testing.T) {
	r := newRig(t, nil)
	got := make(chan Event, 8)
	stop := r.m.Listen("op", func(ev Event) {
		if ev.Kind == EventReport {
			got <- ev
		}
	})
	defer stop()
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "go"})
	if err != nil {
		t.Fatal(err)
	}
	name := ToolkitName
	var relay, allowed, guided bool
	_ = filepath.WalkDir(filepath.Join(r.m.cfg.Dir, "workers", in.ID), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := os.ReadFile(path)
		relay = relay || strings.Contains(string(b), `"mcp"`) && strings.Contains(string(b), `"`+name+`"`)
		allowed = allowed || strings.Contains(string(b), `"mcp__`+name+`"`)
		guided = guided || filepath.Base(path) == "CLAUDE.md" && strings.Contains(string(b), "report_result") && strings.Contains(string(b), name)
		return nil
	})
	if !relay || !allowed || !guided {
		t.Errorf("toolkit relay %v, allowed %v, guide %v", relay, allowed, guided)
	}

	if err := os.WriteFile(filepath.Join(in.Dir, "menu.png"), []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Report{
		{Kind: ReportResult, Text: "menu", Files: []string{outside}},
		{Kind: ReportResult, Text: "menu", Files: []string{"../x.png"}},
		{Kind: ReportResult, Text: "menu", Files: []string{"missing.png"}},
		{Kind: ReportQuestion, Text: "which?", Files: []string{"menu.png"}},
		{Kind: ReportResult, Text: " "},
	} {
		if err := r.m.report(in.ID, bad); err == nil {
			t.Errorf("report %+v was taken", bad)
		}
	}
	if err := r.m.report(in.ID, Report{Kind: ReportResult, Text: "Cepelinai 7.90", Files: []string{filepath.Join(in.Dir, "menu.png")}}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-got:
		if ev.Report.Text != "Cepelinai 7.90" || len(ev.Report.Files) != 1 || ev.Report.Files[0] != "menu.png" || ev.Worker.ID != in.ID {
			t.Errorf("report event %+v", ev.Report)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no report event")
	}
	if len(got) != 0 {
		t.Error("a refused report was emitted")
	}
}
