package worker

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/term/recording"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
)

// TestRealCoreKEK: once the key-encryption key's variables are held, neither
// the herdr core wisp starts nor a worker in its terminals has them.
// WISP_TEST_HERDR=1 turns it on.
func TestRealCoreKEK(t *testing.T) {
	if os.Getenv("WISP_TEST_HERDR") != "1" {
		t.Skip("set WISP_TEST_HERDR=1 to run against a real herdr core")
	}
	if _, err := exec.LookPath("hc"); err != nil {
		t.Skip("no hc on PATH")
	}
	for _, name := range []string{secrets.EnvKEKFile, secrets.EnvKEK} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "orbit-kek")
			t.Setenv("ORBIT_MARKER", "1")
			defer secrets.HoldKEKEnv()()
			dir, _ := filepath.EvalSymlinks(t.TempDir())
			out := filepath.Join(dir, "env")
			fake := filepath.Join(dir, "claude")
			if err := os.WriteFile(fake, []byte("#!/bin/sh\nenv > '"+out+"'\n"), 0o700); err != nil { //nolint:gosec // a test script
				t.Fatal(err)
			}
			r := newRealRig(t, dir, fake)
			if _, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "hello"}); err != nil {
				t.Fatalf("Start: %v", err)
			}
			r.waitEvent(EventFinished)
			b, err := os.ReadFile(out) //nolint:gosec // the test's own file
			if err != nil {
				t.Fatal(err)
			}
			env := "\n" + string(b)
			if strings.Contains(env, "\n"+secrets.EnvKEK) || strings.Contains(env, "orbit-kek") {
				t.Error("the worker got the key's variables")
			}
			if !strings.Contains(env, "\nORBIT_MARKER=1") {
				t.Error("not wisp's environment")
			}
		})
	}
}

// TestRealCore runs a worker in a real herdr core (hc and herdr-core on
// PATH) with a stand-in for Claude Code. WISP_TEST_HERDR=1 turns it on.
func TestRealCore(t *testing.T) {
	if os.Getenv("WISP_TEST_HERDR") != "1" {
		t.Skip("set WISP_TEST_HERDR=1 to run against a real herdr core")
	}
	if _, err := exec.LookPath("hc"); err != nil {
		t.Skip("no hc on PATH")
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	fake := filepath.Join(dir, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf 'fake claude started, oom %s\\r\\n' \"$(cat /proc/self/oom_score_adj)\"\nsleep 1\nexit 0\n"), 0o700); err != nil { //nolint:gosec // a test script
		t.Fatal(err)
	}
	r := newRealRig(t, dir, fake)
	// The kernel is to kill a worker before wisp.
	want := "fake claude started"
	if own, err := os.ReadFile("/proc/self/oom_score_adj"); err == nil {
		n, _ := strconv.Atoi(strings.TrimSpace(string(own)))
		want += ", oom " + strconv.Itoa(min(n+oomExtra, 1000))
	}
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "hello"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ev := r.waitEvent(EventFinished)
	if ev.Worker.ExitCode == nil || *ev.Worker.ExitCode != 0 {
		t.Fatalf("finished = %+v", ev.Worker)
	}
	eventually(t, "the recording", func() bool {
		res, err := recording.Read(os.DirFS(r.m.RecordingDir(in.ID)), 0)
		if err != nil {
			return false
		}
		var out strings.Builder
		for _, rec := range res.Records {
			out.Write(rec.Data)
		}
		return strings.Contains(out.String(), want)
	})
}

// TestRealCoreCrash: workers that outlived a wisp that was killed, with or
// without its core, are ended before the next one starts any, so the limit
// holds. WISP_TEST_HERDR=1 turns it on.
func TestRealCoreCrash(t *testing.T) {
	if os.Getenv("WISP_TEST_HERDR") != "1" {
		t.Skip("set WISP_TEST_HERDR=1 to run against a real herdr core")
	}
	if _, err := exec.LookPath("hc"); err != nil {
		t.Skip("no hc on PATH")
	}
	for _, coreToo := range []bool{false, true} {
		t.Run("core killed "+strconv.FormatBool(coreToo), func(t *testing.T) {
			dir, _ := filepath.EvalSymlinks(t.TempDir())
			pids, fake := filepath.Join(dir, "pids"), filepath.Join(dir, "claude")
			if err := os.WriteFile(fake, []byte("#!/bin/sh\necho $$ >> '"+pids+"'\nexec sleep 300\n"), 0o700); err != nil { //nolint:gosec // a test script
				t.Fatal(err)
			}
			alive := func() (n, started int) {
				b, _ := os.ReadFile(pids) //nolint:gosec // the test's own file
				for _, f := range strings.Fields(string(b)) {
					started++
					// A dead one may stay a zombie, which has no command line.
					if cmd, err := os.ReadFile("/proc/" + f + "/cmdline"); err == nil && len(cmd) > 0 {
						n++
					}
				}
				return n, started
			}
			start := func(m *Manager, want int) {
				t.Helper()
				for range 2 {
					if _, err := m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "hello"}); err != nil {
						t.Fatalf("Start: %v", err)
					}
				}
				// Both: a shell that has noted its pid may still be starting sleep.
				eventually(t, "the workers to run", func() bool { n, started := alive(); return n == 2 && started == want })
			}
			old := newRealRig(t, dir, fake).m
			start(old, 2)
			// The end of a killed wisp: nothing is stopped or told.
			st, err := old.core.ServerStatus(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			old.cancel()
			<-old.hooksDone
			_ = old.core.Close()
			if coreToo {
				p, err := os.FindProcess(st.PID)
				if err == nil {
					err = p.Kill()
				}
				if err != nil {
					t.Fatal(err)
				}
				// Its socket, not its process: a dying process loses its command line
				// before its files, and a core started meanwhile reaches the old one.
				paths, err := coreHome(t, dir).Paths()
				if err != nil {
					t.Fatal(err)
				}
				eventually(t, "the core to end", func() bool {
					c, err := net.Dial("unix", paths.Socket)
					if err == nil {
						_ = c.Close()
					}
					return err != nil
				})
			}
			if n, _ := alive(); n != 2 {
				t.Fatalf("%d workers outlived the crash, want 2: the test shows nothing", n)
			}
			m := newRealRig(t, dir, fake).m
			// Open has had the core end them; a process that was killed may keep its command line for a moment.
			eventually(t, "the old workers to end", func() bool { n, _ := alive(); return n == 0 })
			start(m, 4)
			if n, _ := alive(); n != 2 {
				t.Errorf("%d workers run, want 2", n)
			}
		})
	}
}

// TestRealClaude runs Claude Code itself: WISP_TEST_CLAUDE=1 with
// CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY set. It costs a turn.
func TestRealClaude(t *testing.T) {
	if os.Getenv("WISP_TEST_CLAUDE") != "1" {
		t.Skip("set WISP_TEST_CLAUDE=1 (and a credential) to run real Claude Code")
	}
	auth := settings.Auth{OAuthToken: os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"), APIKey: os.Getenv("ANTHROPIC_API_KEY")}
	if auth.OAuthToken != "" {
		auth.APIKey = ""
	}
	if auth.OAuthToken == "" && auth.APIKey == "" {
		t.Skip("no credential")
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	r := newRealRig(t, dir, "claude")
	r.m.cfg.Auth = func() (settings.Auth, error) { return auth, nil }
	in, err := r.m.Start(t.Context(), Spec{Operator: "op", Thread: "t-1", Goal: "Write the word ready to a file named ready.txt, then reply done."})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(in.Dir, "ready.txt")); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	r.waitEventFor(EventTurn, 3*time.Minute)
	text, err := r.m.Screen(t.Context(), in.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("screen:\n%s", text)
	if _, err := r.m.Stop(t.Context(), in.ID); err != nil {
		t.Fatal(err)
	}
}

// coreHome is where the core of a wisp with data directory dir runs.
func coreHome(t *testing.T, dir string) core.Home {
	t.Helper()
	home := core.Home{Dir: filepath.Join(dir, "herdr"), Session: "wisp"}
	if _, err := home.Paths(); err != nil { // as startCore does
		run, err := runDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		home.Dir = filepath.Join(run, "herdr")
	}
	return home
}

// killCore kills what is left of dir's core after a failed test: the core, its
// holders and their programs. They are told apart by their state directory,
// which no other process has.
func killCore(t *testing.T, state string) {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return // no way to tell which processes are ours
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		env, err := os.ReadFile("/proc/" + e.Name() + "/environ")
		if err != nil || !slices.Contains(strings.Split(string(env), "\x00"), "XDG_STATE_HOME="+state) {
			continue
		}
		if p, err := os.FindProcess(pid); err == nil && p.Kill() == nil {
			t.Logf("killed process %d, which the test left running", pid)
		}
	}
}

func newRealRig(t *testing.T, dir, claude string) *rig {
	t.Helper()
	// Registered first, so it runs after Close, and also when Open fails.
	state := coreHome(t, dir).Dir + "/state"
	t.Cleanup(func() { killCore(t, state) })
	m, err := Open(t.Context(), Config{Dir: dir, Hook: []string{"/usr/bin/false"}, Claude: claude})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &rig{t: t, m: m}
	m.Listen("op", func(ev Event) {
		r.mu.Lock()
		r.evs = append(r.evs, ev)
		r.mu.Unlock()
	})
	t.Cleanup(m.Close)
	return r
}
