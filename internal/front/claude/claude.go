// Package claude runs the Front's session as one long-lived headless Claude
// Code process (go-x claude/headless), isolated from the machine's
// configuration: the Front's system prompt instead of Claude Code's, no
// tools, MCP servers, settings files or slash commands, in an empty working
// directory.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// Config configures sessions.
type Config struct {
	// Bare runs the CLI with --bare. It needs ANTHROPIC_API_KEY: --bare
	// never reads a subscription login.
	Bare         bool
	MaxBudgetUSD float64
	// Auth returns the credential, read at each start; nil or a zero Auth
	// leaves the CLI its own environment and login. An error fails the start.
	Auth func() (settings.Auth, error)
	// Options are extra headless options (tests: WithBinary).
	Options []headless.Option
	Log     *slog.Logger
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

// Starter returns a front.StartFunc that starts sessions with cfg.
func Starter(cfg Config) front.StartFunc {
	return func(ctx context.Context, model, prompt string) (front.Session, error) {
		return Start(ctx, cfg, model, prompt)
	}
}

// Session is one CLI process. It is not safe for concurrent use.
type Session struct {
	s        *headless.Session
	dir      string
	now      func() time.Time
	id       string
	lastCost float64
	watch    claudefail.Watch
}

// ErrSessionChanged reports that the CLI switched sessions mid-run.
var ErrSessionChanged = errors.New("claude: session id changed")

// maxRetries is how often claude retries an overloaded or unreachable service
// before it reports it, 10 times by default: someone waits for the answer, maybe
// on a call. With a service that failed at once, claude 2.1.317 took 19 s for 5
// retries and 171 s for 10.
const maxRetries = "5"

// Start starts a session.
func Start(ctx context.Context, cfg Config, model, prompt string) (*Session, error) {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	var auth settings.Auth
	if cfg.Auth != nil {
		var err error
		if auth, err = cfg.Auth(); err != nil {
			return nil, &claudefail.Error{Cause: claudefail.SignIn, Err: fmt.Errorf("claude: credential: %w", err)}
		}
	}
	dir, err := os.MkdirTemp("", "wisp-front-")
	if err != nil {
		return nil, fmt.Errorf("claude: working dir: %w", err)
	}
	opts := []headless.Option{
		headless.WithSystemPrompt(prompt),
		headless.WithTools(),
		headless.WithStrictMCPConfig(),
		headless.WithSettingSources(),
		headless.WithDisableSlashCommands(),
		headless.WithExcludeDynamicSections(),
		headless.WithPartialMessages(),
		headless.WithDir(dir),
		headless.WithLogger(log),
		headless.WithEnv("CLAUDE_CODE_MAX_RETRIES", maxRetries),
	}
	if model != "" {
		opts = append(opts, headless.WithModel(model))
	}
	if cfg.Bare {
		opts = append(opts, headless.WithBare())
	}
	if cfg.MaxBudgetUSD > 0 {
		opts = append(opts, headless.WithMaxBudgetUSD(cfg.MaxBudgetUSD))
	}
	opts = append(opts, claudeauth.Options(auth)...)
	s, err := headless.New().Start(ctx, append(opts, cfg.Options...)...)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("claude: start: %w", claudeauth.Explain(err, claudeauth.MissingHost))
	}
	return &Session{s: s, dir: dir, now: now}, nil
}

// Turn sends text and reads the turn to its result.
func (s *Session) Turn(ctx context.Context, text string) (front.Answer, error) {
	t0 := s.now()
	if _, err := s.s.SendText(ctx, text); err != nil {
		return front.Answer{}, fmt.Errorf("claude: send: %w", err)
	}
	s.watch.Begin()
	l := &life{ctx: ctx}
	a, cum, err := read(s.s.Turn(ctx), &s.watch, l, t0, s.now, s.lastCost)
	if cum > 0 {
		s.lastCost = cum
	}
	if err != nil {
		// A turn cut while claude retried has its cause all the same.
		if cause, _ := claudefail.Of(err); l.retrying && ctx.Err() != nil && cause == claudefail.Other {
			err = &claudefail.Error{Cause: claudefail.Service, Err: err}
		}
		return a, err
	}
	a.SessionID = s.s.SessionID()
	if s.id == "" {
		s.id = a.SessionID
	} else if a.SessionID != s.id {
		return a, fmt.Errorf("%w: %s → %s", ErrSessionChanged, s.id, a.SessionID)
	}
	return a, nil
}

// Close ends the process and removes its working directory.
func (s *Session) Close() error {
	return errors.Join(s.s.Close(), os.RemoveAll(s.dir))
}

// life follows what claude is doing in one turn, to tell the Front how long
// a silence to expect (front.Alive).
type life struct {
	ctx context.Context // the turn's
	// retrying: the last request failed and no answer has come since.
	retrying bool
	// thinking: a thinking block is open.
	thinking bool
}

// thinkingExtra is how much longer claude may be silent while the model
// thinks: the API may leave the text of the thinking out, and promises no
// interval for its pings. A compaction needs none: claude repeats its status
// every 30 s while it compacts (claude 2.1.317).
const thinkingExtra = 90 * time.Second

// see reports one of claude's messages.
func (l *life) see(m headless.Message) {
	var wait time.Duration
	switch m := m.(type) {
	case *headless.APIRetry:
		l.retrying = true
		wait = time.Duration(m.RetryDelayMS) * time.Millisecond
	case *headless.StreamEvent:
		l.retrying = false
		var e struct {
			Type  string `json:"type"`
			Block struct {
				Type string `json:"type"`
			} `json:"content_block"`
		}
		if json.Unmarshal(m.Event, &e) != nil {
			break
		}
		switch e.Type {
		case "content_block_start":
			l.thinking = e.Block.Type == "thinking" || e.Block.Type == "redacted_thinking"
		case "content_block_stop":
			l.thinking = false
		}
	case *headless.AssistantMessage:
		// One with an error is claude's own report of a failed request.
		if m.Error == "" {
			l.retrying = false
		}
	}
	if l.thinking {
		wait += thinkingExtra
	}
	front.Alive(l.ctx, wait)
}

// firstWords matches output whose first block has started its body, or a
// self-closing none, which says nothing.
var firstWords = regexp.MustCompile(`^\s*<[a-z]+[^>]*[^/]>\s*\S|^\s*<[a-z]+[^>]*/>`)

// read reads one turn's messages up to the result. It returns the
// session's cumulative cost too: total_cost_usd counts the whole session,
// so a turn's cost is the difference.
func read(msgs func(func(headless.Message, error) bool), watch *claudefail.Watch, l *life, t0 time.Time, now func() time.Time, lastCost float64) (front.Answer, float64, error) {
	var a front.Answer
	var cum float64
	var texts []string
	var streamed strings.Builder
	for m, err := range msgs {
		if err != nil {
			a.Total = now().Sub(t0)
			return a, cum, watch.Fail(fmt.Errorf("claude: turn: %w", err))
		}
		watch.See(m)
		l.see(m)
		switch m := m.(type) {
		case *headless.SystemInit:
			a.Model = m.Model
		case *headless.StreamEvent:
			if d, ok := m.TextDelta(); ok && d != "" && m.ParentToolUseID == "" {
				at := now().Sub(t0)
				if a.TTFT == 0 {
					a.TTFT = at
				}
				streamed.WriteString(d)
				if a.FirstWords == 0 && firstWords.MatchString(streamed.String()) {
					a.FirstWords = at
				}
			}
		case *headless.AssistantMessage:
			if m.ParentToolUseID != "" {
				continue
			}
			for _, b := range m.Content {
				switch b := b.(type) {
				case headless.ThinkingBlock:
					a.Thinking = append(a.Thinking, b.Thinking)
				case headless.RedactedThinkingBlock:
					a.Thinking = append(a.Thinking, "(redacted)")
				}
			}
			if a.TTFT == 0 && m.Text() != "" {
				a.TTFT = now().Sub(t0)
			}
			if a.FirstWords == 0 && firstWords.MatchString(m.Text()) {
				a.FirstWords = now().Sub(t0)
			}
			texts = append(texts, m.Text())
		case *headless.CompactBoundary:
			a.Compacted = true
		case *headless.Result:
			a.Total = now().Sub(t0)
			a.Usage = front.Usage{Input: m.Usage.InputTokens, Output: m.Usage.OutputTokens,
				CacheRead: m.Usage.CacheReadInputTokens, CacheWrite: m.Usage.CacheCreationInputTokens}
			cum = m.TotalCostUSD
			a.CostUSD = m.TotalCostUSD - lastCost
			if a.CostUSD < 0 { // the CLI reported a per-turn cost
				a.CostUSD = m.TotalCostUSD
			}
			a.Raw = m.Result
			if strings.TrimSpace(a.Raw) == "" {
				a.Raw = strings.Join(texts, "\n")
			}
			if m.IsError {
				return a, cum, watch.Fail(fmt.Errorf("claude: turn: %w", m.Err()))
			}
		}
	}
	return a, cum, nil
}
