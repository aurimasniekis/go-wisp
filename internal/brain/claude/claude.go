// Package claude runs brain sessions as headless Claude Code processes (go-x
// claude/headless), normally in a container (go-x hostexec). The container is
// the sandbox: a session has every tool and no permission prompts
// (bypassPermissions).
//
// Each launch is configured with a go-x claude/settings profile: the brain
// prompt (appended to Claude Code's own), the skills, the setup's MCP servers
// with their deny rules and secrets, and the credential. The profile's files
// are written into the container; credentials and secrets go only into the
// process environment. The in-process servers of a session (its brain tools)
// are served from this process through go-x mcpbridge.
package claude

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"
	"github.com/aurimasniekis/go-x/mcpbridge"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
	"github.com/aurimasniekis/go-wisp/internal/claudefail"
)

// Config configures the engine.
type Config struct {
	// Host is where claude runs; nil is this machine.
	Host *hostexec.Host
	// WorkRoot is the directory, on Host, under which each session gets its
	// own working directory; empty means /work. It must be a real path.
	WorkRoot string
	// ConfigDir is the Claude Code configuration directory on Host
	// (CLAUDE_CONFIG_DIR), shared by the sessions; empty means
	// WorkRoot/.claude-config.
	ConfigDir string
	// Auth is the credential, passed in the process environment only.
	Auth settings.Auth
	// Profile is laid over the engine's own: the setup's MCP servers, their
	// deny rules and secrets (tools.Set.Profile).
	Profile settings.Profile
	// MaxTurns bounds the model's tool-use steps in one brain turn; zero
	// means 40.
	MaxTurns int
	// Options are extra headless options (tests: WithBinary).
	Options []headless.Option
	Log     *slog.Logger
}

// Engine starts sessions. It implements brain.Engine.
type Engine struct {
	cfg Config
	// mu guards the shared config directory and the hash of the files last
	// written there.
	mu      sync.Mutex
	applied []byte
}

// New returns an Engine.
func New(cfg Config) *Engine {
	if cfg.WorkRoot == "" {
		cfg.WorkRoot = "/work"
	}
	if cfg.ConfigDir == "" {
		cfg.ConfigDir = path.Join(cfg.WorkRoot, ".claude-config")
	}
	if cfg.MaxTurns == 0 {
		cfg.MaxTurns = 40
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Engine{cfg: cfg}
}

// Start starts a session, or resumes one when spec.Resume is set.
func (e *Engine) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	dir := path.Join(e.cfg.WorkRoot, safe(spec.Thread))
	launch, err := e.prepare(ctx, dir, spec)
	if err != nil {
		return nil, err
	}
	opts := []headless.Option{
		headless.WithDir(dir),
		headless.WithPermissionMode(headless.PermissionBypass),
		headless.WithMaxTurns(e.cfg.MaxTurns),
		headless.WithLogger(e.cfg.Log),
		headless.WithoutEnv(launch.Unset...),
		headless.WithArgs(launch.Args...), // after every flag headless builds
	}
	if e.cfg.Host != nil {
		opts = append(opts, headless.WithHost(e.cfg.Host))
	}
	if spec.Model != "" {
		opts = append(opts, headless.WithModel(spec.Model))
	}
	if spec.Resume != "" {
		opts = append(opts, headless.WithResume(spec.Resume))
	}
	if len(spec.Deny) > 0 {
		opts = append(opts, headless.WithDisallowedTools(spec.Deny...))
	}
	for _, env := range []map[string]string{launch.Env, launch.SecretEnv} {
		for k, v := range env {
			opts = append(opts, headless.WithEnv(k, v))
		}
	}
	if spec.Compacting != nil {
		// claude waits for the hook's answer before it compacts.
		opts = append(opts, headless.WithHook(headless.HookPreCompact, "", func(context.Context, headless.HookInput) (headless.HookOutput, error) {
			spec.Compacting()
			return headless.HookOutput{}, nil
		}))
	}
	var bridges []*mcpbridge.Bridge
	for name, srv := range spec.Servers {
		b := mcpbridge.New(srv)
		bridges = append(bridges, b)
		opts = append(opts, headless.WithSDKMCPServer(name, b))
	}
	s, err := headless.New().Start(ctx, append(opts, e.cfg.Options...)...)
	if err != nil {
		for _, b := range bridges {
			_ = b.Close()
		}
		// The conversation is gone (a new container without the old one's
		// volume): every later start would fail too, so begin a new one.
		if spec.Resume != "" && resumeLost(err) {
			e.cfg.Log.Warn("claude: the conversation to resume is gone, starting a new one", "thread", spec.Thread, "err", err)
			spec.Resume = ""
			conv, err := e.Start(ctx, spec)
			if c, ok := conv.(*Conv); ok {
				c.afresh = true
			}
			return conv, err
		}
		fix := claudeauth.MissingBrain
		if e.cfg.Host == nil {
			fix = claudeauth.MissingHost
		}
		return nil, fmt.Errorf("claude: start: %w", claudeauth.Explain(err, fix))
	}
	return &Conv{s: s, bridges: bridges}, nil
}

// resumeLost reports whether err says there is no conversation to resume.
// claude says so on standard error (headless.ErrResumeFailed), or in an
// error result, which headless does not classify.
func resumeLost(err error) bool {
	return errors.Is(err, headless.ErrResumeFailed) || strings.Contains(strings.ToLower(err.Error()), "no conversation found")
}

// killed names the likely cause of exit status 137, SIGKILL: the kernel
// ending a process that reached the container's memory limit.
func killed(err error) error {
	if ee, ok := errors.AsType[*headless.ExitError](err); ok && ee.Code == 137 {
		return fmt.Errorf("%w (killed; a likely cause is the brain's memory limit, --brain-memory)", err)
	}
	return err
}

// prepare renders the session's profile, writes its files and returns how to
// launch claude. The config directory is shared: its files (session settings,
// MCP configuration, prompt) are written only when they changed, one session
// at a time. The project files (skills) go to the session's own directory.
func (e *Engine) prepare(ctx context.Context, dir string, spec brain.StartSpec) (settings.Launch, error) {
	files := map[string]settings.File{}
	for name, body := range spec.Skills {
		files["skills/"+safe(name)+"/SKILL.md"] = settings.File{Data: []byte(body)}
	}
	p := settings.MergeProfiles(settings.Profile{
		Project:        &settings.ProjectScope{Scope: settings.Scope{Files: files}},
		SettingSources: []settings.SettingSource{settings.SourceProject}, // skills in the work dir
		SystemPrompt:   spec.Prompt,
		StrictMCP:      true,
		Auth:           e.cfg.Auth,
	}, e.cfg.Profile)
	b, err := p.Render(settings.Layout{ConfigDir: e.cfg.ConfigDir, WorkDir: dir})
	if err != nil {
		return settings.Launch{}, fmt.Errorf("claude: profile: %w", err)
	}
	opts := []settings.ApplyOption{settings.WithLogger(e.cfg.Log)}
	if err := e.applyConfig(ctx, b.Config, opts); err != nil {
		return settings.Launch{}, err
	}
	if err := settings.Apply(ctx, e.cfg.Host, dir, b.Project, opts...); err != nil {
		return settings.Launch{}, fmt.Errorf("claude: work dir: %w", err)
	}
	return b.Launch, nil
}

func (e *Engine) applyConfig(ctx context.Context, t *settings.Tree, opts []settings.ApplyOption) error {
	h := sha256.New()
	for name, f := range t.All() {
		_, _ = fmt.Fprintf(h, "%s\x00%o\x00%d\x00%d\x00", name, f.Mode, f.Apply, len(f.Data))
		_, _ = h.Write(f.Data)
	}
	sum := h.Sum(nil)
	e.mu.Lock()
	defer e.mu.Unlock()
	if bytes.Equal(sum, e.applied) {
		return nil
	}
	if err := settings.Apply(ctx, e.cfg.Host, e.cfg.ConfigDir, t, opts...); err != nil {
		return fmt.Errorf("claude: config dir: %w", err)
	}
	e.applied = sum
	return nil
}

// safe makes a name usable as one path element.
func safe(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}

// Conv is one claude process. Turns must not overlap.
type Conv struct {
	s       *headless.Session
	bridges []*mcpbridge.Bridge
	afresh  bool
	watch   claudefail.Watch
}

// Afresh implements brain.Afresher.
func (c *Conv) Afresh() bool { return c.afresh }

// Turn implements brain.Conversation: it sends text and reads up to the turn's
// result.
func (c *Conv) Turn(ctx context.Context, text string, ended func(brain.ToolCall)) (brain.TurnResult, error) {
	t0 := time.Now()
	var res brain.TurnResult
	if _, err := c.s.SendText(ctx, text); err != nil {
		return res, fmt.Errorf("claude: send: %w", killed(err))
	}
	calls := map[string]int{}
	var texts []string
	c.watch.Begin()
	for m, err := range c.s.Turn(ctx) {
		if err != nil {
			res.Duration = time.Since(t0)
			return res, c.watch.Fail(fmt.Errorf("claude: turn: %w", killed(err)))
		}
		c.watch.See(m)
		switch m := m.(type) {
		case *headless.SystemInit:
			res.Model = m.Model
			res.MCP = mcpProblems(m)
		case *headless.AssistantMessage:
			if m.ParentToolUseID != "" {
				continue // a subagent's steps
			}
			res.Thinking = append(res.Thinking, m.Thinking()...)
			for _, b := range m.Content {
				if b, ok := b.(headless.ToolUseBlock); ok {
					calls[b.ID] = len(res.Tools)
					res.Tools = append(res.Tools, brain.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input, At: time.Now(), Unfinished: true})
				}
			}
			if t := m.Text(); t != "" {
				texts = append(texts, t)
			}
		case *headless.UserMessage:
			for _, b := range m.Content {
				if b, ok := b.(headless.ToolResultBlock); ok {
					if i, ok := calls[b.ToolUseID]; ok {
						tc := &res.Tools[i]
						tc.Output, tc.IsError, tc.Unfinished = resultText(b.Content), b.IsError, false
						tc.DurationMS = float64(time.Since(tc.At)) / float64(time.Millisecond)
						delete(calls, b.ToolUseID)
						if ended != nil {
							ended(*tc)
						}
					}
				}
			}
		case *headless.Result:
			res.Duration = time.Since(t0)
			res.Input, res.Output = m.Usage.InputTokens, m.Usage.OutputTokens
			res.CacheRead, res.CacheWrite = m.Usage.CacheReadInputTokens, m.Usage.CacheCreationInputTokens
			res.Steps, res.CostUSD = m.NumTurns, m.TurnCostUSD
			res.Text = strings.Join(texts, "\n")
			res.SessionID = c.s.SessionID()
			if m.IsError {
				return res, c.watch.Fail(fmt.Errorf("claude: turn: %w", m.Err()))
			}
		}
	}
	if res.SessionID == "" {
		res.SessionID = c.s.SessionID()
	}
	return res, nil
}

// mcpProblems lists the servers that failed or need a login, and any
// configuration errors.
func mcpProblems(m *headless.SystemInit) []string {
	var out []string
	for _, s := range m.MCPServers {
		if s.Status == "failed" || s.Status == "needs-auth" {
			out = append(out, s.Name+": "+s.Status)
		}
	}
	switch e := strings.TrimSpace(string(m.MCPServerErrors)); e {
	case "", "null", "[]", "{}":
	default:
		out = append(out, "config: "+cut(e))
	}
	return out
}

// resultText flattens a tool result (a string or text blocks), cut to a
// size fit for an item.
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var blocks []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &blocks) == nil {
			var parts []string
			for _, b := range blocks {
				if b.Text != "" {
					parts = append(parts, b.Text)
				}
			}
			s = strings.Join(parts, "\n")
		} else {
			s = string(raw)
		}
	}
	return cut(s)
}

// MaxToolOutput is how much of a tool's output an item keeps: enough for
// a whole listing (a page of spaces, a playlist) to read as JSON.
const MaxToolOutput = 64 << 10

// cut shortens s to a size fit for an item, at a character's edge, and
// marks the cut with "…".
func cut(s string) string {
	if len(s) <= MaxToolOutput {
		return s
	}
	n := MaxToolOutput
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// Close ends the process and its bridges.
func (c *Conv) Close() error {
	errs := []error{c.s.Close()}
	for _, b := range c.bridges {
		errs = append(errs, b.Close())
	}
	return errors.Join(errs...)
}
