// Package claude runs brain sessions as headless Claude Code processes (go-x
// claude/headless), normally in a container (go-x hostexec). The container is
// the sandbox: a session has every tool and no permission prompts
// (bypassPermissions). The brain prompt is appended to Claude Code's own, and
// the session's MCP servers are served from this process through go-x
// mcpbridge, so their credentials never enter the container.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/hostexec"
	"github.com/aurimasniekis/go-x/mcpbridge"

	"github.com/aurimasniekis/go-wisp/internal/brain"
)

// Config configures the engine.
type Config struct {
	// Host is where claude runs; nil is this machine.
	Host *hostexec.Host
	// WorkRoot is the directory, on Host, under which each session gets its
	// own working directory.
	WorkRoot string
	// Env is extra environment for claude, such as the credential. Values
	// are never logged.
	Env map[string]string
	// MaxTurns bounds the model's tool-use steps in one brain turn; zero
	// means 40.
	MaxTurns int
	// Options are extra headless options (tests: WithBinary).
	Options []headless.Option
	Log     *slog.Logger
}

// Engine starts sessions. It implements brain.Engine.
type Engine struct{ cfg Config }

// New returns an Engine.
func New(cfg Config) *Engine {
	if cfg.WorkRoot == "" {
		cfg.WorkRoot = "/work"
	}
	if cfg.MaxTurns == 0 {
		cfg.MaxTurns = 40
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Engine{cfg: cfg}
}

// The session's own user writes and reads its files: owner-only modes.

func (e *Engine) mkdir(ctx context.Context, dir string) error {
	if e.cfg.Host == nil {
		return os.MkdirAll(dir, 0o700)
	}
	return e.cfg.Host.MkdirAll(ctx, dir, 0o700)
}

func (e *Engine) write(ctx context.Context, name string, data []byte) error {
	if e.cfg.Host == nil {
		return os.WriteFile(name, data, 0o600)
	}
	return e.cfg.Host.WriteFile(ctx, name, data, 0o600)
}

// Start starts a session, or resumes one when spec.Resume is set.
func (e *Engine) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	dir := path.Join(e.cfg.WorkRoot, safe(spec.Thread))
	if err := e.mkdir(ctx, dir); err != nil {
		return nil, fmt.Errorf("claude: work dir: %w", err)
	}
	for name, body := range spec.Skills {
		p := path.Join(dir, ".claude", "skills", safe(name), "SKILL.md")
		if err := e.mkdir(ctx, path.Dir(p)); err != nil {
			return nil, fmt.Errorf("claude: skill %s: %w", name, err)
		}
		if err := e.write(ctx, p, []byte(body)); err != nil {
			return nil, fmt.Errorf("claude: skill %s: %w", name, err)
		}
	}
	opts := []headless.Option{
		headless.WithDir(dir),
		headless.WithPermissionMode(headless.PermissionBypass),
		headless.WithAppendSystemPrompt(spec.Prompt),
		headless.WithSettingSources(headless.SourceProject), // skills in the work dir
		headless.WithMaxTurns(e.cfg.MaxTurns),
		headless.WithLogger(e.cfg.Log),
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
	for k, v := range e.cfg.Env {
		opts = append(opts, headless.WithEnv(k, v))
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
		return nil, fmt.Errorf("claude: start: %w", err)
	}
	return &Conv{s: s, bridges: bridges}, nil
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
}

// Turn sends text and reads up to the turn's result.
func (c *Conv) Turn(ctx context.Context, text string) (brain.TurnResult, error) {
	t0 := time.Now()
	var res brain.TurnResult
	if _, err := c.s.SendText(ctx, text); err != nil {
		return res, fmt.Errorf("claude: send: %w", err)
	}
	calls := map[string]int{}
	var texts []string
	for m, err := range c.s.Turn(ctx) {
		if err != nil {
			res.Duration = time.Since(t0)
			return res, fmt.Errorf("claude: turn: %w", err)
		}
		switch m := m.(type) {
		case *headless.SystemInit:
			res.Model = m.Model
		case *headless.AssistantMessage:
			if m.ParentToolUseID != "" {
				continue // a subagent's steps
			}
			res.Thinking = append(res.Thinking, m.Thinking()...)
			for _, b := range m.Content {
				if b, ok := b.(headless.ToolUseBlock); ok {
					calls[b.ID] = len(res.Tools)
					res.Tools = append(res.Tools, brain.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input})
				}
			}
			if t := m.Text(); t != "" {
				texts = append(texts, t)
			}
		case *headless.UserMessage:
			for _, b := range m.Content {
				if b, ok := b.(headless.ToolResultBlock); ok {
					if i, ok := calls[b.ToolUseID]; ok {
						res.Tools[i].Output, res.Tools[i].IsError = resultText(b.Content), b.IsError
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
				return res, fmt.Errorf("claude: turn: %w", m.Err())
			}
		}
	}
	if res.SessionID == "" {
		res.SessionID = c.s.SessionID()
	}
	return res, nil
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
	const maxLen = 4000
	if len(s) > maxLen {
		s = s[:maxLen] + "…"
	}
	return s
}

// Close ends the process and its bridges.
func (c *Conv) Close() error {
	errs := []error{c.s.Close()}
	for _, b := range c.bridges {
		errs = append(errs, b.Close())
	}
	return errors.Join(errs...)
}
