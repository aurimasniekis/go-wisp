package pulsefeed_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/pulsefeed"
)

// fakePulse is a Pulse MCP server: states, and events stored by time.
type fakePulse struct {
	mu     sync.Mutex
	states []map[string]any
	events []map[string]any
	calls  []map[string]any
	down   bool
}

func (p *fakePulse) server() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "pulse", Version: "v0"}, nil)
	text := func(v any) *mcp.CallToolResult {
		b, _ := json.Marshal(v)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "list_states"}, func(_ context.Context, _ *mcp.CallToolRequest, _ map[string]any) (*mcp.CallToolResult, any, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.down {
			return nil, nil, fmt.Errorf("pulse is down")
		}
		return text(map[string]any{"states": p.states}), nil, nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "search_events"}, func(_ context.Context, _ *mcp.CallToolRequest, in map[string]any) (*mcp.CallToolResult, any, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.calls = append(p.calls, in)
		since, _ := time.Parse(time.RFC3339Nano, in["since"].(string))
		var out []map[string]any
		for _, e := range p.events {
			at, _ := time.Parse(time.RFC3339Nano, e["stream_time"].(string))
			if !at.Before(since) {
				out = append(out, e)
			}
		}
		// Two per page, to page.
		start := 0
		if c, ok := in["cursor"].(string); ok {
			_, _ = fmt.Sscan(c, &start)
		}
		next := ""
		end := min(start+2, len(out))
		if end < len(out) {
			next = fmt.Sprint(end)
		}
		return text(map[string]any{"events": out[start:end], "next": next}), nil, nil
	})
	return srv
}

type rec struct {
	mu   sync.Mutex
	got  []string
	seed []string
}

func (r *rec) SeedState(_ context.Context, name string, v any, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seed = append(r.seed, fmt.Sprintf("%s=%v", name, v))
	return nil
}

func (r *rec) State(_ context.Context, name string, v any, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, fmt.Sprintf("state %s=%v", name, v))
	return nil
}

func (r *rec) Event(_ context.Context, id, subject string, data map[string]any, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, fmt.Sprintf("event %s %s %v", id, subject, data))
	return nil
}

func (r *rec) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.got
	r.got = nil
	return out
}

func TestFeed(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339Nano) }
	p := &fakePulse{states: []map[string]any{{"name": "home.away", "value": false, "since": ts(-time.Hour)}, {"name": "car.speed", "value": 0}}}
	dials := 0
	r := &rec{}
	f := pulsefeed.New(pulsefeed.Config{Target: r, Subject: "evt.>", Now: func() time.Time { return t0 }, Dial: func(ctx context.Context) (pulsefeed.Caller, error) {
		dials++
		ct, st := mcp.NewInMemoryTransports()
		if _, err := p.server().Connect(ctx, st, nil); err != nil {
			return nil, err
		}
		return mcp.NewClient(&mcp.Implementation{Name: "t", Version: "v0"}, nil).Connect(ctx, ct, nil)
	}})
	f.Start(t0)
	ctx := t.Context()

	// The first read seeds the states without changes; an event from before
	// the start is not read.
	p.events = []map[string]any{{"id": "e0", "subject": "evt.old.x", "stream_time": ts(-time.Minute), "data": `{"a":1}`}}
	if err := f.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); len(got) != 0 {
		t.Fatalf("first read: %q", got)
	}
	if len(r.seed) != 2 {
		t.Fatalf("seeded %q", r.seed)
	}

	// A change, a state that went away, and three events over two pages:
	// a JSON string payload, an object, plain text.
	p.mu.Lock()
	p.states = []map[string]any{{"name": "home.away", "value": true, "since": ts(time.Minute)}}
	p.events = append(p.events,
		map[string]any{"id": "e1", "subject": "evt.backup.nas.failed", "stream_time": ts(time.Second), "data": `{"host":"nas"}`},
		map[string]any{"id": "e2", "subject": "evt.home.door.opened", "stream_time": ts(2 * time.Second), "data": map[string]any{"door": "back"}},
		map[string]any{"id": "e3", "subject": "evt.note", "stream_time": ts(2 * time.Second), "data": "hello"})
	p.mu.Unlock()
	if err := f.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"state home.away=true", "state car.speed=<nil>", "event e1 evt.backup.nas.failed map[host:nas]",
		"event e2 evt.home.door.opened map[door:back]", "event e3 evt.note map[raw:hello]"}
	if got := r.take(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	// Nothing new: the events at the last time are not read twice.
	if err := f.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); len(got) != 0 {
		t.Fatalf("read again: %q", got)
	}
	if st := f.Status(); !st.Connected || st.Events != 3 || st.States != 2 {
		t.Errorf("status %+v", st)
	}

	// A failure is reported; Run's next read dials again.
	p.mu.Lock()
	p.down = true
	p.mu.Unlock()
	if err := f.Poll(ctx); err == nil {
		t.Fatal("no error while Pulse is down")
	}
	if st := f.Status(); st.Connected || st.Error == "" {
		t.Errorf("status while down: %+v", st)
	}
	if dials != 1 {
		t.Errorf("%d dials", dials)
	}
}
