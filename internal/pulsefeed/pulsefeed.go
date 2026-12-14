// Package pulsefeed reads an operator's Pulse through its MCP server and
// feeds the events and state changes to the operator's assistant (docs/brain.md,
// "Pulse"). Pulse's MCP has no live subscription, so the feed polls
// search_events and list_states; the first read seeds the states without
// counting them as changes, and events are read from then on.
package pulsefeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Defaults.
const (
	DefaultSubject = "evt.>"
	DefaultEvery   = 5 * time.Second
	// maxPages bounds the event pages read in one poll (50 events each).
	maxPages = 10
)

// Target receives what the feed reads: an assistant.
type Target interface {
	// SeedState sets a state's value without it counting as a change.
	SeedState(ctx context.Context, name string, value any, at time.Time) error
	State(ctx context.Context, name string, value any, at time.Time) error
	Event(ctx context.Context, id, subject string, data map[string]any, at time.Time) error
}

// Caller calls a tool of the Pulse MCP server; *mcp.ClientSession is one.
type Caller interface {
	CallTool(ctx context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error)
	Close() error
}

// Config configures a Feed.
type Config struct {
	// Dial connects to the Pulse server; the feed dials again after a
	// failed read.
	Dial    func(ctx context.Context) (Caller, error)
	Target  Target
	Subject string
	Every   time.Duration
	Now     func() time.Time
	Log     *slog.Logger
}

// Status is what the feed has done, for the console.
type Status struct {
	Subject   string    `json:"subject"`
	Connected bool      `json:"connected"`
	Error     string    `json:"error,omitempty"`
	Events    int       `json:"events"`
	States    int       `json:"states"`
	LastRead  time.Time `json:"last_read,omitzero"`
}

// Feed polls Pulse. Create it with New and call Run.
type Feed struct {
	cfg Config

	mu sync.Mutex
	st Status

	conn   Caller
	since  time.Time
	seen   map[string]time.Time // event ids read at or after since
	states map[string]string    // name -> JSON value
	seeded bool
}

// New returns a Feed.
func New(cfg Config) *Feed {
	if cfg.Subject == "" {
		cfg.Subject = DefaultSubject
	}
	if cfg.Every <= 0 {
		cfg.Every = DefaultEvery
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Feed{cfg: cfg, st: Status{Subject: cfg.Subject}, seen: map[string]time.Time{}, states: map[string]string{}}
}

// Status returns what the feed has done so far.
func (f *Feed) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

// Run reads Pulse every period until ctx ends. A failed read is logged
// when its error changes, and the next read dials again.
func (f *Feed) Run(ctx context.Context) {
	f.since = f.cfg.Now().UTC()
	t := time.NewTicker(f.cfg.Every)
	defer t.Stop()
	defer f.disconnect()
	last := ""
	for {
		err := f.Poll(ctx)
		if ctx.Err() != nil {
			return
		}
		msg := ""
		if err != nil {
			msg = err.Error()
			f.disconnect()
		}
		if msg != last {
			if err != nil {
				f.cfg.Log.Warn("pulse feed: read failed", "subject", f.cfg.Subject, "err", err)
			} else if last != "" {
				f.cfg.Log.Info("pulse feed: reading again", "subject", f.cfg.Subject)
			}
			last = msg
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (f *Feed) disconnect() {
	if f.conn != nil {
		_ = f.conn.Close()
		f.conn = nil
	}
	f.mu.Lock()
	f.st.Connected = false
	f.mu.Unlock()
}

// Poll reads once: the states, then the events since the last read. Run
// calls it; tests may call it directly (after setting the start with
// Start).
func (f *Feed) Poll(ctx context.Context) error {
	err := f.poll(ctx)
	f.mu.Lock()
	f.st.Connected, f.st.Error = err == nil, ""
	if err != nil {
		f.st.Error = err.Error()
	} else {
		f.st.LastRead = f.cfg.Now()
	}
	f.mu.Unlock()
	return err
}

// Start sets the time events are read from (Run sets it to now).
func (f *Feed) Start(at time.Time) { f.since = at.UTC() }

type pulseState struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
	Since time.Time       `json:"since"`
}

type pulseEvent struct {
	ID         string          `json:"id"`
	Subject    string          `json:"subject"`
	StreamTime time.Time       `json:"stream_time"`
	Data       json.RawMessage `json:"data"`
}

func (f *Feed) poll(ctx context.Context) error {
	if f.conn == nil {
		c, err := f.cfg.Dial(ctx)
		if err != nil {
			return fmt.Errorf("connect: %w", err)
		}
		f.conn = c
	}
	var st struct {
		States []pulseState `json:"states"`
	}
	if err := f.call(ctx, "list_states", map[string]any{}, &st); err != nil {
		return err
	}
	var errs []error
	now := f.cfg.Now()
	present := map[string]bool{}
	for _, s := range st.States {
		present[s.Name] = true
		v := string(s.Value)
		if old, ok := f.states[s.Name]; ok && old == v {
			continue
		}
		f.states[s.Name] = v
		at := s.Since
		if at.IsZero() {
			at = now
		}
		if !f.seeded {
			errs = append(errs, f.cfg.Target.SeedState(ctx, s.Name, value(s.Value), at))
			continue
		}
		errs = append(errs, f.cfg.Target.State(ctx, s.Name, value(s.Value), at))
		f.count(0, 1)
	}
	for name := range f.states {
		if !present[name] { // a state that went away is unknown now
			delete(f.states, name)
			errs = append(errs, f.cfg.Target.State(ctx, name, nil, now))
			f.count(0, 1)
		}
	}
	f.seeded = true

	// The query stays the same across one read's pages (the cursor belongs
	// to it); since moves after the read.
	cursor, from, next := "", f.since.Format(time.RFC3339Nano), f.since
	for range maxPages {
		args := map[string]any{"subject": f.cfg.Subject, "since": from, "oldest_first": true, "limit": 50}
		if cursor != "" {
			args["cursor"] = cursor
		}
		var page struct {
			Events []pulseEvent `json:"events"`
			Next   string       `json:"next"`
		}
		if err := f.call(ctx, "search_events", args, &page); err != nil {
			f.since = next // what was read is not read again
			return errors.Join(append(errs, err)...)
		}
		for _, e := range page.Events {
			if _, ok := f.seen[e.ID]; ok || e.ID == "" {
				continue
			}
			f.seen[e.ID] = e.StreamTime
			if e.StreamTime.After(next) {
				next = e.StreamTime.UTC()
			}
			errs = append(errs, f.cfg.Target.Event(ctx, e.ID, e.Subject, data(e.Data), e.StreamTime))
			f.count(1, 0)
		}
		if page.Next == "" || len(page.Events) == 0 {
			break
		}
		cursor = page.Next
	}
	f.since = next
	// since is inclusive: remember only the ids read at it.
	for id, at := range f.seen {
		if at.Before(f.since) {
			delete(f.seen, id)
		}
	}
	return errors.Join(errs...)
}

func (f *Feed) count(events, states int) {
	f.mu.Lock()
	f.st.Events += events
	f.st.States += states
	f.mu.Unlock()
}

func (f *Feed) call(ctx context.Context, tool string, args map[string]any, out any) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := f.conn.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}
	var text string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text = t.Text
			break
		}
	}
	if res.IsError {
		return fmt.Errorf("%s: %s", tool, text)
	}
	b := []byte(text)
	if res.StructuredContent != nil {
		if b, err = json.Marshal(res.StructuredContent); err != nil {
			return fmt.Errorf("%s: %w", tool, err)
		}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s: unexpected answer: %w", tool, err)
	}
	return nil
}

// value decodes a state's JSON value.
func value(raw json.RawMessage) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

// data decodes an event's payload: an object, an object encoded in a
// string, or anything else under "raw".
func data(raw json.RawMessage) map[string]any {
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		return m
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if json.Unmarshal([]byte(s), &m) == nil {
			return m
		}
		if s == "" {
			return nil
		}
		return map[string]any{"raw": s}
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return map[string]any{"raw": string(raw)}
}
