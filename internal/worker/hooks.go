package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/claude/hooks"
	"github.com/aurimasniekis/go-x/herdr/core"
)

// maxSocketPath keeps Unix socket paths under every platform's limit.
const maxSocketPath = 100

// runDir is a short private directory for sockets and staged secrets:
// Dir/run when its paths fit, else one in the temporary directory named
// after Dir. It must be a directory of ours that nobody else can open.
func runDir(dir string) (string, error) {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s", os.Getuid(), dir))
	name := "wisp-" + hex.EncodeToString(sum[:4])
	var d string
	for _, c := range []string{filepath.Join(dir, "run"), filepath.Join(os.TempDir(), name), filepath.Join("/tmp", name)} {
		// It holds the hooks socket and, when the core's home moves
		// there, the core's sockets.
		if _, err := (core.Home{Dir: filepath.Join(c, "herdr"), Session: "wisp"}).Paths(); err == nil &&
			len(c)+len("/hooks.sock") <= maxSocketPath {
			d = c
			break
		}
	}
	if d == "" {
		return "", fmt.Errorf("worker: no directory short enough for sockets for %s", dir)
	}
	if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("worker: %w", err)
	}
	fi, err := os.Lstat(d)
	if err != nil {
		return "", fmt.Errorf("worker: %w", err)
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 || !owned(fi) {
		return "", fmt.Errorf("worker: %s is not a private directory of this user", d)
	}
	return d, nil
}

// coreRetryWait is how long after a failed start of the core the second one
// comes.
const coreRetryWait = time.Second

// startCore starts an isolated herdr core under dir/herdr, or under the
// run directory when the core's socket path would be too long there.
func startCore(ctx context.Context, dir, run string) (*core.Client, func(), error) {
	home := core.Home{Dir: filepath.Join(dir, "herdr"), Session: "wisp"}
	if _, err := home.Paths(); err != nil {
		home.Dir = filepath.Join(run, "herdr")
	}
	if err := os.MkdirAll(home.Dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("worker: herdr: %w", err)
	}
	notes := false
	if err := home.Write(ctx, nil, core.Config{Notes: &notes, Headless: &core.Size{Cols: DefaultCols, Rows: DefaultRows}}); err != nil {
		return nil, nil, fmt.Errorf("worker: herdr: %w", err)
	}
	cli, err := home.CLI(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("worker: herdr: %w", err)
	}
	st, err := cli.StartServer(ctx)
	if err != nil {
		// Once more, a moment later: a core that is still dying takes the
		// start's connection and drops it.
		select {
		case <-ctx.Done():
		case <-time.After(coreRetryWait):
			st, err = cli.StartServer(ctx)
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("worker: herdr: start the core (is herdr-core installed?): %w", err)
	}
	killFirst(st.PID)
	for _, h := range st.Holders {
		killFirst(h.PID)
	}
	c, err := home.Dial(ctx)
	if err != nil {
		_, _ = cli.StopServer(context.WithoutCancel(ctx))
		return nil, nil, fmt.Errorf("worker: herdr: %w", err)
	}
	return c, func() {
		_ = c.Close()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = cli.StopServer(sctx)
	}, nil
}

// serveHooks listens for the hook commands of the workers' Claude Code.
func (m *Manager) serveHooks() error {
	if len(m.cfg.Hook) == 0 {
		return errors.New("worker: no hook command")
	}
	sock := filepath.Join(m.run, "hooks.sock")
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("worker: hooks: %w", err)
	}
	m.hooks = &hooks.Server{Logger: m.cfg.Log, PermissionTimeout: m.cfg.PermissionLimit, Network: "unix", Address: sock}
	m.hooks.OnHook(hooks.HookPermissionRequest, m.permission)
	m.serveToolkit()
	m.hooksDone = make(chan struct{})
	go func() {
		defer close(m.hooksDone)
		if err := m.hooks.Serve(m.ctx, l); err != nil && m.ctx.Err() == nil {
			m.cfg.Log.Warn("worker: hooks", "err", err)
		}
	}()
	return nil
}

// permission holds a worker's permission request until it is decided, the
// worker ends, or the time runs out (a deny).
func (m *Manager) permission(ctx context.Context, session string, in hooks.HookInput) (hooks.HookOutput, error) {
	m.mu.Lock()
	j, ok := m.workers[session]
	if !ok || !j.info.Live() {
		m.mu.Unlock()
		return hooks.DenyPermission("no such worker"), nil
	}
	j.seq++
	r := &request{Permission: Permission{ID: fmt.Sprintf("p%d", j.seq), Tool: in.ToolName, Summary: summarize(in),
		Input: in.ToolInput, Asked: m.cfg.Now().UTC()}, in: in, ch: make(chan decision, 1)}
	j.pending[r.ID] = r
	snap := j.snapshot()
	m.mu.Unlock()
	m.emit(Event{Kind: EventPermission, Worker: snap, Permission: &r.Permission})

	d := m.decision(ctx, j, r)
	var out hooks.HookOutput
	switch {
	case !d.allow:
		why := d.why
		if why == "" {
			why = "the operator said no"
		}
		out = hooks.DenyPermission(why)
	case d.always:
		ups := suggestions(in)
		m.mu.Lock()
		for _, u := range ups {
			for _, rule := range u.Rules {
				j.info.Rules = append(j.info.Rules, ruleText(rule))
			}
		}
		m.mu.Unlock()
		out = hooks.AllowPermissionWith(nil, ups...)
	default:
		out = hooks.AllowPermission()
	}
	m.mu.Lock()
	snap = j.snapshot()
	m.mu.Unlock()
	m.save(snap)
	ev := Event{Kind: EventDecided, Worker: snap, Permission: &r.Permission, Allowed: d.allow}
	if d.unanswered {
		ev.Why, ev.Cut = d.why, d.cut
		m.cfg.Log.Warn("worker: permission denied", "worker", session, "permission", r.ID, "why", d.why)
	}
	m.emit(ev)
	return out, nil
}

// decision waits for the answer to r, Config.PermissionTimeout from when the
// session was last busy (Spec.Busy): while it has a turn to run or another
// question open, the operator may not have been asked yet, or their answer
// waits there. ctx ends after Config.PermissionLimit whatever the session
// does, or when the hook that asks goes away, and without an answer the
// request is denied.
func (m *Manager) decision(ctx context.Context, j *job, r *request) decision {
	tick := time.NewTicker(min(time.Second, max(m.cfg.PermissionTimeout/20, time.Millisecond)))
	defer tick.Stop()
	since := time.Now()
	for {
		why, cut := "nobody answered in time", false
		select {
		case d := <-r.ch:
			return d
		case <-ctx.Done():
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				why = fmt.Sprintf("nobody answered within %s, the longest a request waits", m.cfg.PermissionLimit)
			case m.ctx.Err() == nil:
				why, cut = "the permission hook was cut before an answer", true
			}
		case <-tick.C:
			if j.busy != nil && j.busy(j.info.ID, r.ID) {
				since = time.Now()
				continue
			}
			if time.Since(since) < m.cfg.PermissionTimeout {
				continue
			}
		}
		m.mu.Lock()
		_, open := j.pending[r.ID]
		delete(j.pending, r.ID)
		m.mu.Unlock()
		if !open {
			return <-r.ch // answered at the last moment
		}
		return decision{why: why, cut: cut, unanswered: true}
	}
}

// suggestions are the allow rules Claude Code offered with the request, or
// one for the tool (with the exact command, for Bash).
func suggestions(in hooks.HookInput) []hooks.PermissionUpdate {
	var raw struct {
		Suggestions []hooks.PermissionUpdate `json:"permission_suggestions"`
	}
	var out []hooks.PermissionUpdate
	if json.Unmarshal(in.Raw, &raw) == nil {
		for _, u := range raw.Suggestions {
			if u.Type == "addRules" && u.Behavior == "allow" && len(u.Rules) > 0 {
				u.Destination = "session"
				out = append(out, u)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	rule := hooks.PermissionRule{ToolName: in.ToolName}
	if in.ToolName == "Bash" {
		rule.RuleContent = field(in.ToolInput, "command")
	}
	return []hooks.PermissionUpdate{hooks.AllowRules(rule)}
}

func ruleText(r hooks.PermissionRule) string {
	if r.RuleContent == "" {
		return r.ToolName
	}
	return r.ToolName + "(" + r.RuleContent + ")"
}

func field(raw json.RawMessage, name string) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	s, _ := m[name].(string)
	return s
}

// summarize says in one line what a tool call wants.
func summarize(in hooks.HookInput) string {
	for _, k := range []string{"command", "file_path", "path", "url", "pattern", "query", "prompt"} {
		if v := field(in.ToolInput, k); v != "" {
			return in.ToolName + ": " + clip(v, 300)
		}
	}
	return in.ToolName + ": " + clip(string(in.ToolInput), 300)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// safe makes a path segment of s.
func safe(s string) string {
	s = unsafeChars.ReplaceAllString(s, "_")
	if s == "" || s == "." || s == ".." {
		return "_"
	}
	return s
}

// GiveFiles copies files into a worker's directory, under attachments/.
func GiveFiles(dir string, files []File) error { return giveFiles(dir, files) }

// giveFiles copies files into dir/attachments.
func giveFiles(dir string, files []File) error {
	if len(files) == 0 {
		return nil
	}
	to := filepath.Join(dir, "attachments")
	if err := os.MkdirAll(to, 0o700); err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	for _, f := range files {
		name := filepath.Base(f.Name)
		if name == "." || name == ".." || name == "/" {
			return fmt.Errorf("worker: a file without a name (%q)", f.Name)
		}
		if err := copyFile(f.Path, filepath.Join(to, name)); err != nil {
			return fmt.Errorf("worker: give %s: %w", name, err)
		}
	}
	return nil
}

func copyFile(from, to string) error {
	src, err := os.Open(from) //nolint:gosec // the caller's file
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // in the worker's directory
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}
