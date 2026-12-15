// Package mcpcheck checks the setup's MCP servers from wisp: it connects to
// each with its secrets, lists its tools and keeps the result, for the
// console's Test button, the Health page and the mcp health check.
//
// HTTP and SSE servers are checked every few minutes and after a change;
// stdio servers only when asked, since checking one starts its command on
// this host (the brain runs it in its container).
package mcpcheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/tools"
)

// States of a server.
const (
	StateOK       = "ok"
	StateFailed   = "failed"
	StateNoSecret = "missing_secret"
	// StateUntested is a stdio server nobody has tested yet.
	StateUntested = "untested"
)

// Timeout bounds one check.
const Timeout = 15 * time.Second

// Result is a server's last check.
type Result struct {
	Name      string     `json:"name"`
	Transport string     `json:"transport"`
	Target    string     `json:"target" doc:"The URL, or the command, as the setup writes it (secret references unexpanded)"`
	State     string     `json:"state" enum:"ok,failed,missing_secret,untested"`
	Error     string     `json:"error,omitempty"`
	Tools     []string   `json:"tools,omitempty"`
	LatencyMS int64      `json:"latency_ms,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	// UsedBy names what uses it: brain, workers, ability:<id>, pulse:<operator>.
	UsedBy []string `json:"used_by,omitempty"`
	// OnHost marks a stdio server's check: run on this host, not in the brain's container.
	OnHost bool `json:"on_host,omitempty"`
}

// Config configures a Checker.
type Config struct {
	DB     *store.DB
	Lookup func(string) string
	Log    *slog.Logger
	// Dial connects to a resolved server; default tools.Dial.
	Dial func(ctx context.Context, d settings.MCPServer) (Session, error)
	Now  func() time.Time
}

// Session is a connected server.
type Session interface {
	Tools(ctx context.Context) ([]string, error)
	Close() error
}

// Checker keeps the servers' last results.
type Checker struct {
	cfg  Config
	mu   sync.Mutex
	last map[string]Result
	kick chan struct{}
}

// New returns a Checker.
func New(cfg Config) *Checker {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Dial == nil {
		cfg.Dial = dial
	}
	return &Checker{cfg: cfg, last: map[string]Result{}, kick: make(chan struct{}, 1)}
}

// Run checks the servers now, every interval and after Changed, until ctx ends.
func (c *Checker) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		c.CheckAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.kick:
		}
	}
}

// Changed asks for a check soon (the setup or a secret changed).
func (c *Checker) Changed() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// CheckAll checks every HTTP and SSE server, and lists stdio ones with their
// last manual result.
func (c *Checker) CheckAll(ctx context.Context) {
	d, err := setup.Load(ctx, c.cfg.DB)
	if err != nil {
		c.cfg.Log.Warn("mcp check: load the setup", "err", err)
		return
	}
	next := map[string]Result{}
	for name, s := range d.MCP {
		if stdio(s.Def) {
			r := c.get(name)
			if r.State == "" || r.Target != target(s.Def) {
				r = Result{State: StateUntested}
			}
			r.Name, r.Transport, r.Target, r.UsedBy, r.OnHost = name, transport(s.Def), target(s.Def), usedBy(d, name), true
			next[name] = r
			continue
		}
		next[name] = c.check(ctx, d, name, s)
	}
	c.mu.Lock()
	prev := c.last
	c.last = next
	c.mu.Unlock()
	for name, r := range next {
		c.logChange(prev[name], r)
	}
}

// logChange logs a server's state when it changes.
func (c *Checker) logChange(prev, r Result) {
	if prev.State == r.State && prev.Error == r.Error {
		return
	}
	if r.State == StateFailed || r.State == StateNoSecret {
		c.cfg.Log.Warn("mcp: server down", "server", r.Name, "state", r.State, "err", r.Error)
		return
	}
	c.cfg.Log.Info("mcp: server", "server", r.Name, "state", r.State, "tools", len(r.Tools), "latency_ms", r.LatencyMS)
}

// Check checks one server now, stdio included.
func (c *Checker) Check(ctx context.Context, name string) (Result, error) {
	d, err := setup.Load(ctx, c.cfg.DB)
	if err != nil {
		return Result{}, err
	}
	s, ok := d.MCP[name]
	if !ok {
		return Result{}, fmt.Errorf("mcp check: %w: no MCP server %q", ErrNotFound, name)
	}
	r := c.check(ctx, d, name, s)
	c.mu.Lock()
	prev := c.last[name]
	c.last[name] = r
	c.mu.Unlock()
	c.logChange(prev, r)
	return r, nil
}

// ErrNotFound is a server the setup doesn't have.
var ErrNotFound = errors.New("not found")

// Status returns every server's last result, by name.
func (c *Checker) Status() []Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Result, 0, len(c.last))
	for _, r := range c.last {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Healthy is nil when every server checked is fine; untested stdio servers
// don't count.
func (c *Checker) Healthy() error {
	var bad []string
	for _, r := range c.Status() {
		if r.State == StateFailed || r.State == StateNoSecret {
			bad = append(bad, fmt.Sprintf("%s: %s", r.Name, r.Error))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

func (c *Checker) get(name string) Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last[name]
}

func (c *Checker) check(ctx context.Context, d setup.Data, name string, s tools.Server) Result {
	at := c.cfg.Now()
	r := Result{Name: name, Transport: transport(s.Def), Target: target(s.Def), UsedBy: usedBy(d, name), OnHost: stdio(s.Def), CheckedAt: &at}
	def, err := s.Resolved(c.cfg.Lookup)
	if err != nil {
		r.State, r.Error = StateNoSecret, err.Error()
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	start := time.Now()
	sess, err := c.cfg.Dial(ctx, def)
	if err == nil {
		r.Tools, err = sess.Tools(ctx)
		_ = sess.Close()
	}
	r.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		r.State, r.Error = StateFailed, redact(err.Error(), s, c.cfg.Lookup)
		return r
	}
	sort.Strings(r.Tools)
	r.State = StateOK
	return r
}

// redact takes the server's secret values out of an error, which may quote a
// URL or a header.
func redact(msg string, s tools.Server, lookup func(string) string) string {
	for _, name := range s.Secrets() {
		if v := lookup(name); len(v) >= 4 {
			msg = strings.ReplaceAll(msg, v, "${"+name+"}")
		}
	}
	return msg
}

func stdio(d settings.MCPServer) bool {
	return d.Type == "" || d.Type == settings.TransportStdio
}

func transport(d settings.MCPServer) string {
	if stdio(d) {
		return "stdio"
	}
	return string(d.Type)
}

func target(d settings.MCPServer) string {
	if stdio(d) {
		return strings.TrimSpace(d.Command + " " + strings.Join(d.Args, " "))
	}
	return d.URL
}

func usedBy(d setup.Data, name string) []string {
	var out []string
	if slices.Contains(d.Brain.MCP, name) {
		out = append(out, "brain")
	}
	if slices.Contains(d.MCP[name].For, tools.ForWorkers) {
		out = append(out, "workers")
	}
	for _, a := range d.Catalog.Abilities {
		if slices.Contains(a.MCP, name) {
			out = append(out, "ability:"+a.ID)
		}
	}
	for _, o := range d.Operators {
		if o.Pulse != nil && o.Pulse.MCP == name {
			out = append(out, "pulse:"+o.ID)
		}
	}
	return out
}

type mcpSession struct{ s *mcp.ClientSession }

func (m mcpSession) Tools(ctx context.Context) ([]string, error) {
	var names []string
	params := &mcp.ListToolsParams{}
	for {
		res, err := m.s.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, t := range res.Tools {
			names = append(names, t.Name)
		}
		if res.NextCursor == "" || len(names) > 1000 {
			return names, nil
		}
		params = &mcp.ListToolsParams{Cursor: res.NextCursor}
	}
}

func (m mcpSession) Close() error { return m.s.Close() }

func dial(ctx context.Context, d settings.MCPServer) (Session, error) {
	s, err := tools.Dial(ctx, d, "wisp-mcp-check")
	if err != nil {
		return nil, err
	}
	return mcpSession{s}, nil
}
