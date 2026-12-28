package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// envDump is a program that writes its environment to out/<name>.<pid> and
// fails.
func envDump(t *testing.T, path, out string) {
	t.Helper()
	name := filepath.Join(out, filepath.Base(path))
	sh := "#!/bin/sh\nenv > '" + name + ".tmp' && mv '" + name + ".tmp' '" + name + "'.$$\nexit 1\n"
	if err := os.WriteFile(path, []byte(sh), 0o700); err != nil { //nolint:gosec // a test's program
		t.Fatal(err)
	}
}

// dumped returns the environments the program name wrote to out.
func dumped(t *testing.T, out, name string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(out, name+".[0-9]*"))
	if err != nil {
		t.Fatal(err)
	}
	var envs []string
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // the test's own file
		if err != nil {
			t.Fatal(err)
		}
		envs = append(envs, string(b))
	}
	return envs
}

// noKEK fails when a child's environment has the key's variables, or the key.
func noKEK(t *testing.T, child, env, key string) {
	t.Helper()
	if strings.Contains("\n"+env, "\n"+secrets.EnvKEK) || strings.Contains(env, key) {
		t.Errorf("%s got the key-encryption key or its variables", child)
	}
	// The environment was passed on at all.
	if !strings.Contains(env, "ORBIT_MARKER=") {
		t.Errorf("%s: not wisp's environment", child)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s", what)
		}
	}
}

// TestChildrenLackKEK: the key commands, chat and serve load the
// key-encryption key from WISP_KEK_FILE and WISP_KEK, and no process they
// start gets either variable.
func TestChildrenLackKEK(t *testing.T) {
	for _, byValue := range []bool{false, true} {
		t.Run(map[bool]string{false: "by file", true: "by value"}[byValue], func(t *testing.T) {
			testChildrenLackKEK(t, byValue)
		})
	}
}

func testChildrenLackKEK(t *testing.T, byValue bool) {
	ctx := t.Context()
	dir, bin, out, folder := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	db := filepath.Join(dir, "wisp.db")
	keyFile := writeKey(t, filepath.Join(t.TempDir(), "kek"))
	b, err := os.ReadFile(keyFile) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(b))
	// Both variables are set in the by-value run too, one of them empty.
	t.Setenv(secrets.EnvKEKFile, keyFile)
	t.Setenv(secrets.EnvKEK, "")
	if byValue {
		t.Setenv(secrets.EnvKEKFile, "")
		t.Setenv(secrets.EnvKEK, key)
	}
	t.Setenv("ORBIT_MARKER", "1")
	t.Setenv(EnvSecretsDir, "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The docker CLI, herdr-core (which the workers' terminals inherit from)
	// and a stdio MCP server.
	for _, name := range []string{"docker", "herdr-core", "orbit-mcp"} {
		envDump(t, filepath.Join(bin, name), out)
	}

	storetest.Seed(t, db)
	conn, err := openDB(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	d.MCP = tools.Set{"orbit": {Def: settings.MCPServer{Command: filepath.Join(bin, "orbit-mcp")}, For: []string{tools.ForWorkers}}}
	if _, err := setup.Seed(ctx, setup.NewStores(conn), d, "test"); err != nil {
		t.Fatal(err)
	}

	// The key command.
	if err := run(ctx, []string{"account", "add", "sam", "--password-stdin", "--db", db}, strings.NewReader("correct horse battery staple\n"), io.Discard); err != nil {
		t.Fatalf("account add: %v", err)
	}
	// run gives the variables back when it returns.
	if os.Getenv(secrets.EnvKEK) == "" && os.Getenv(secrets.EnvKEKFile) == "" {
		t.Fatal("the variables are gone after the command")
	}
	kek, err := secrets.LoadKEK("")
	if err != nil {
		t.Fatal(err)
	}
	kr, err := secrets.OpenKeyring(ctx, conn, kek)
	if err != nil {
		t.Fatal(err)
	}
	token := "stored-token"
	if _, err := secrets.New(conn, kr, nil).Put(ctx, "me", secrets.Put{Name: "CLAUDE_CODE_OAUTH_TOKEN", Value: &token}); err != nil {
		t.Fatal(err)
	}

	t.Run("chat: the Front", func(t *testing.T) {
		fake := pathClaude(t, bin)
		if err := run(ctx, []string{"chat", "--db", db, "--brain=false"}, strings.NewReader("hi\n"), io.Discard); err != nil {
			t.Fatal(err)
		}
		checkCalls(t, fake, "the Front", key, token)
	})

	t.Run("dreams and stock lines", func(t *testing.T) {
		defer secrets.HoldKEKEnv()()
		at := time.Now().Add(-time.Hour)
		if _, err := conn.Write().ExecContext(ctx, `INSERT INTO conversations (id, operator, origin, started_at, last_at, playground)
			VALUES ('c1', 'me', 'operator', 0, 0, 0)`); err != nil {
			t.Fatal(err)
		}
		if err := trace.Insert(ctx, conn, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Conversation: "c1", Type: "operator.message",
			Data: map[string]any{"text": "My sister Ona's birthday is on 3 May."}, Actor: trace.Actor{Kind: trace.ActorOperator}}); err != nil {
			t.Fatal(err)
		}
		lookup := func(string) string { return "" }
		for name, start := range map[string]func(*api.Deps) error{
			"the stock-line writer": func(d *api.Deps) error { _, _, err := d.LineWriter(ctx, "write lines"); return err },
			"a dream": func(d *api.Deps) error {
				_, err := d.Memory.Dream(ctx, "me", memory.Settings{Enabled: true})
				return err
			},
		} {
			fake, err := headlesstest.New(headlesstest.Script{headlesstest.Exit(1)})
			if err != nil {
				t.Fatal(err)
			}
			defer fake.Close()
			deps := &api.Deps{}
			if err := hostClaude(deps, conn, lookup, nil, slog.New(slog.DiscardHandler), headless.WithBinary(fake.Path())); err != nil {
				t.Fatal(err)
			}
			if err := start(deps); err == nil {
				t.Fatal("want the fake's failure")
			}
			checkCalls(t, fake, name, key, "")
		}
	})

	t.Run("brain container", func(t *testing.T) {
		defer secrets.HoldKEKEnv()()
		before := len(dumped(t, out, "docker"))
		st := d.Brain
		st.Image = "wisp-brain:latest"
		if _, _, err := assistant.StartContainer(ctx, setup.Data{Brain: st}, func(string) string { return "api-key" }, nil); err == nil {
			t.Fatal("want the fake's failure")
		}
		envs := dumped(t, out, "docker")
		if len(envs) == before {
			t.Fatal("docker did not run")
		}
		for _, env := range envs {
			noKEK(t, "docker run", env, key)
		}
	})

	t.Run("serve", func(t *testing.T) { testServeKEK(t, byValue, db, out, folder, keyFile, key) })
}

// pathClaude is a fake claude that is "claude" on PATH (bin).
func pathClaude(t *testing.T, bin string) *headlesstest.Fake {
	t.Helper()
	fake, err := headlesstest.New(headlesstest.Script{headlesstest.Handshake(), headlesstest.Exit(1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.Close() })
	sh := "#!/bin/sh\nexec '" + fake.Path() + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(sh), 0o700); err != nil { //nolint:gosec // a test's program
		t.Fatal(err)
	}
	return fake
}

func checkCalls(t *testing.T, fake *headlesstest.Fake, child, key, token string) {
	t.Helper()
	calls, err := fake.Calls()
	if err != nil || len(calls) == 0 {
		t.Fatalf("%s did not run: %v", child, err)
	}
	for _, call := range calls {
		noKEK(t, child, strings.Join(call.Env, "\n"), key)
		// The stored credential: the key was loaded.
		if got, _ := call.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); token != "" && got != token {
			t.Errorf("%s: the stored secret was not read", child)
		}
	}
}

// testServeKEK runs serve: what it starts itself lacks the variables, and its
// secret files know the key it loaded.
func testServeKEK(t *testing.T, byValue bool, db, out, folder, keyFile, key string) {
	for _, name := range []string{"docker", "herdr-core", "orbit-mcp"} {
		files, _ := filepath.Glob(filepath.Join(out, name+".*"))
		for _, f := range files {
			remove(t, f)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, "ORBIT_TOKEN"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	copyFile(t, keyFile, filepath.Join(folder, "OLD_COPY"))

	ctx, cancel := context.WithCancel(t.Context())
	var stdout syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"serve", "--db", db, "--addr", "127.0.0.1:0", "--secrets-dir", folder, "--playground=false"}, strings.NewReader(""), &stdout)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	var base string
	eventually(t, "address from serve", func() bool {
		_, after, ok := strings.Cut(stdout.String(), "wisp console on ")
		if ok {
			base, _, _ = strings.Cut(after, " ")
		}
		return ok
	})
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	var csrf string
	do := func(method, path, body string) (int, []byte) {
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		// --addr named port 0, so sign-in's expected origin does too.
		req.Header.Set("Origin", "http://127.0.0.1:0")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		res, err := client.Do(req) //nolint:gosec // the test's own server
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, b
	}
	if code, b := do(http.MethodPost, "/api/v1/auth/login", `{"username":"sam","password":"correct horse battery staple"}`); code != http.StatusOK {
		t.Fatalf("login: %d %s", code, b)
	}
	code, body := do(http.MethodGet, "/api/v1/auth/me", "")
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(body, &me); code != http.StatusOK || err != nil || me.CSRF == "" {
		t.Fatalf("me: %d %v", code, err)
	}
	csrf = me.CSRF
	// A stdio MCP server runs only when its check is asked for.
	if code, b := do(http.MethodPost, "/api/v1/config/mcp_server/orbit/check", ""); code != http.StatusOK {
		t.Fatalf("check: %d %s", code, b)
	}
	for child, name := range map[string]string{"docker ps": "docker", "herdr-core": "herdr-core", "the MCP server": "orbit-mcp"} {
		eventually(t, "run of "+child, func() bool { return len(dumped(t, out, name)) > 0 })
		for _, env := range dumped(t, out, name) {
			noKEK(t, child, env, key)
		}
	}
	if byValue {
		return // WISP_KEK itself names the key: nothing to replace
	}

	// The key file is replaced while serve runs: a copy of the key it loaded
	// stays refused.
	remove(t, keyFile)
	writeKey(t, keyFile)
	code, body = do(http.MethodGet, "/api/v1/secrets", "")
	var list struct{ Items []secrets.Secret }
	if err := json.Unmarshal(body, &list); code != http.StatusOK || err != nil {
		t.Fatalf("secrets: %d %v", code, err)
	}
	var files []string
	for _, s := range list.Items {
		if s.Source == "file" {
			files = append(files, s.Name)
		}
	}
	if !slices.Equal(files, []string{"ORBIT_TOKEN"}) {
		t.Errorf("secret files listed: %v, want only ORBIT_TOKEN", files)
	}
}
