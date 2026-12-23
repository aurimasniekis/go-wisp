package brain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// script is what a fake session does in its n-th turn: it may call tools
// with call(server, tool, args).
type script func(t *testing.T, n int, text string, call func(server, tool string, args map[string]any) string)

type fakeEngine struct {
	t       *testing.T
	mu      sync.Mutex
	scripts map[string]script // by envelope substring
	starts  []StartSpec
	turns   map[string][]string // thread -> envelopes
	mcp     []string            // MCP servers every turn reports as not connected
	// block, when set, runs at the end of every turn's script (a slow turn).
	block func(ctx context.Context, thread string)
	// closeDelay slows closing a conversation, as stopping a process does.
	closeDelay time.Duration
	// onClose runs as a conversation closes.
	onClose func(thread string)
	// answers are a turn's text by envelope substring (the advisor's).
	answers map[string]string
	// errs fails the next brain turns, with no tools called; turnErr is
	// their error when set.
	errs    int
	turnErr error
	// failAfter fails the running turn once its script has run.
	failAfter bool
	// startErrs fails the next starts, every one when negative.
	startErrs int
	// startErr is what a failing start returns; a plain error when nil.
	startErr error
	// failStart, when set, says which other starts fail.
	failStart func() bool
	// onStart runs during the n-th start.
	onStart func(n int)
	// cutCall is a tool whose call every turn ends before.
	cutCall string
	// compact says the conversation is compacted as the next turn begins.
	compact bool
}

func (f *fakeEngine) Start(ctx context.Context, spec StartSpec) (Conversation, error) {
	f.mu.Lock()
	f.starts = append(f.starts, spec)
	fail := f.startErrs != 0
	if f.startErrs > 0 {
		f.startErrs--
	}
	n, hook, failStart := len(f.starts), f.onStart, f.failStart
	f.mu.Unlock()
	fail = fail || failStart != nil && failStart()
	if hook != nil {
		hook(n)
	}
	if fail {
		if f.startErr != nil {
			return nil, f.startErr
		}
		return nil, errors.New("no such container")
	}
	clients := map[string]*mcp.ClientSession{}
	for name, srv := range spec.Servers {
		ct, st := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, st, nil); err != nil {
			return nil, err
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "fake", Version: "v0"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			return nil, err
		}
		clients[name] = cs
	}
	return &fakeConv{f: f, spec: spec, clients: clients}, nil
}

type fakeConv struct {
	f       *fakeEngine
	spec    StartSpec
	clients map[string]*mcp.ClientSession
}

func (c *fakeConv) Turn(ctx context.Context, text string, ended func(ToolCall)) (TurnResult, error) {
	c.f.mu.Lock()
	c.f.turns[c.spec.Thread] = append(c.f.turns[c.spec.Thread], text)
	n := len(c.f.turns[c.spec.Thread])
	var sc script
	for k, v := range c.f.scripts {
		if strings.Contains(text, k) {
			sc = v
		}
	}
	c.f.mu.Unlock()
	res := TurnResult{SessionID: "claude-" + c.spec.Thread, Model: "fake-model", CostUSD: 0.01, MCP: c.f.mcp}
	c.f.mu.Lock()
	for k, v := range c.f.answers {
		if strings.Contains(text, k) {
			res.Text = v
		}
	}
	c.f.mu.Unlock()
	if _, ok := c.clients["brain"]; !ok {
		sc = nil // the advisor: no tools, it only answers
	} else {
		c.f.mu.Lock()
		fail := c.f.errs > 0
		if fail {
			c.f.errs--
		}
		err := c.f.turnErr
		compact := c.f.compact
		c.f.compact = false
		c.f.mu.Unlock()
		if compact && c.spec.Compacting != nil {
			c.spec.Compacting()
		}
		if fail {
			if err == nil {
				err = errors.New("API overloaded")
			}
			return res, err
		}
	}
	if c.clients["brain"] == nil {
		return res, nil
	}
	call := func(server, tool string, args map[string]any) string {
		r, err := c.clients[server].CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			c.f.t.Errorf("%s/%s: %v", server, tool, err)
			return ""
		}
		var parts []string
		for _, c := range r.Content {
			switch c := c.(type) {
			case *mcp.TextContent:
				parts = append(parts, c.Text)
			case *mcp.ImageContent:
				parts = append(parts, fmt.Sprintf("<image %s, %d bytes>", c.MIMEType, len(c.Data)))
			}
		}
		out := strings.Join(parts, "\n")
		in, _ := json.Marshal(args)
		tc := ToolCall{Name: "mcp__" + server + "__" + tool, Input: in, Output: out, IsError: r.IsError}
		res.Tools = append(res.Tools, tc)
		ended(tc)
		if r.IsError {
			return "ERROR: " + out
		}
		return out
	}
	if sc != nil {
		sc(c.f.t, n, text, call)
	}
	if c.f.cutCall != "" {
		res.Tools = append(res.Tools, ToolCall{Name: c.f.cutCall, Unfinished: true})
	}
	c.f.mu.Lock()
	block := c.f.block
	c.f.mu.Unlock()
	c.f.mu.Lock()
	failAfter := c.f.failAfter
	c.f.failAfter = false
	c.f.mu.Unlock()
	if failAfter {
		return res, errors.New("API overloaded")
	}
	if block != nil {
		block(ctx, c.spec.Thread)
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
	}
	return res, nil
}

func (c *fakeConv) Close() error {
	time.Sleep(c.f.closeDelay)
	c.f.mu.Lock()
	hook := c.f.onClose
	c.f.mu.Unlock()
	if hook != nil {
		hook(c.spec.Thread)
	}
	for _, cs := range c.clients {
		_ = cs.Close()
	}
	return nil
}

var t0 = time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC) // 08:00 in Vilnius

type rig struct {
	sup   *Supervisor
	eng   *fakeEngine
	clock *clock.Fake
	items *trace.Mem
	mu    sync.Mutex
	notes []front.Note
	// unshown keeps the notes from the operator: the Front has yet to pass
	// them on.
	unshown bool
}

func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	return newRigWith(t, cfg, &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}})
}

// newRigWith is newRig with an engine that is set up before the supervisor
// restores, and so before it starts anything.
func newRigWith(t *testing.T, cfg Config, eng *fakeEngine) *rig {
	t.Helper()
	return newRigAt(t, cfg, eng, t0)
}

// newRigAt is newRigWith with a clock that starts at now: the supervisor reads
// it while it restores.
func newRigAt(t *testing.T, cfg Config, eng *fakeEngine, now time.Time) *rig {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Vilnius")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{eng: eng, clock: clock.NewFake(now), items: &trace.Mem{}}
	cfg.Clock, cfg.Location, cfg.Engine, cfg.Sink, cfg.Operator = r.clock, loc, r.eng, r.items, "op1"
	ready := make(chan struct{})
	cfg.OnNote = func(ns ...front.Note) {
		r.mu.Lock()
		r.notes = append(r.notes, ns...)
		unshown := r.unshown
		r.mu.Unlock()
		<-ready
		for _, n := range ns {
			if !unshown {
				r.sup.Shown(n.ID)
			}
		}
	}
	sup, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.sup = sup
	close(ready)
	t.Cleanup(func() { _ = sup.Close() })
	return r
}

func (r *rig) on(key string, sc script) {
	r.eng.mu.Lock()
	r.eng.scripts[key] = sc
	r.eng.mu.Unlock()
}

func (r *rig) quiet(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := r.sup.Quiet(ctx); err != nil {
		t.Fatal("not quiet:", err)
	}
}

// advance moves the clock and fires what is due.
func (r *rig) advance(t *testing.T, d time.Duration) {
	t.Helper()
	r.clock.Advance(d)
	r.sup.Tick()
	r.quiet(t)
}

func (r *rig) task(t *testing.T, tk front.Task) {
	t.Helper()
	if err := r.sup.Task(tk); err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
}

func (r *rig) Notes() []front.Note {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]front.Note(nil), r.notes...)
}

func (r *rig) session(t *testing.T, thread string) SessionView {
	t.Helper()
	for _, s := range r.sup.Sessions() {
		if s.Thread == thread {
			return s
		}
	}
	t.Fatalf("no session %s", thread)
	return SessionView{}
}

// of returns the items of one type.
func (r *rig) of(typ string) []trace.Item {
	var out []trace.Item
	for _, it := range r.items.Items() {
		if it.Type == typ {
			out = append(out, it)
		}
	}
	return out
}

func data(t *testing.T, it trace.Item) map[string]any {
	t.Helper()
	b, err := json.Marshal(it.Data)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTaskTellFinish(t *testing.T) {
	r := newRig(t, Config{})
	r.on("buy milk", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Reminder set for 6 pm."})
		call("brain", "finish", map[string]any{"summary": "done"})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "remind me to buy milk at 6", Said: "remind me 2 buy milk at 6 <pls>"})
	if n := r.Notes(); len(n) != 1 || n[0].Kind != front.NoteTell || n[0].Thread != "J1" || n[0].Urgency != UrgencyNormal {
		t.Fatalf("notes = %+v", n)
	}
	s := r.session(t, "J1")
	if s.State != StateDone || s.Turns != 1 || s.ClaudeID != "claude-J1" || s.Summary != "done" {
		t.Fatalf("session = %+v", s)
	}
	// The envelope is in the operator's zone.
	if env := r.eng.turns["J1"][0]; !strings.Contains(env, `<turn now="Mon 2026-12-14 08:00" zone="Europe/Vilnius">`) {
		t.Fatalf("envelope: %s", env)
	}
	// The operator's own words go with the task, escaped.
	if env := r.eng.turns["J1"][0]; !strings.Contains(env, "remind me to buy milk at 6\n<said>remind me 2 buy milk at 6 &lt;pls&gt;</said></wake>") {
		t.Fatalf("envelope without the operator's words: %s", env)
	}
}

func TestItemsShareTheTurnSpan(t *testing.T) {
	r := newRig(t, Config{})
	r.on("parcel", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "watch_state", map[string]any{"name": "home.away", "condition": "= true", "note": "parcel"})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "when I leave, remind me of the parcel"})
	turns := r.of("brain.turn")
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	span := turns[0].ID
	if turns[0].Span != span || len(turns[0].CausedBy) != 1 {
		t.Fatalf("turn item = %+v", turns[0])
	}
	for _, typ := range []string{"brain.hold", "brain.tool_call", "brain.turn_end"} {
		its := r.of(typ)
		if len(its) == 0 {
			t.Fatalf("no %s", typ)
		}
		for _, it := range its {
			if it.Span != span || it.Thread != "J1" || it.Trace != "op1" || it.Actor.Kind != trace.ActorBrain {
				t.Errorf("%s = %+v", typ, it)
			}
		}
	}
	if end := r.of("brain.turn_end")[0]; end.Actor.Model != "fake-model" || end.Actor.Session != "claude-J1" {
		t.Errorf("turn_end actor = %+v", end.Actor)
	}
	for _, typ := range []string{"brain.session", "brain.wake", "brain.route"} {
		if its := r.of(typ); len(its) != 1 || its[0].Span != "" || its[0].Thread != "J1" {
			t.Errorf("%s = %+v", typ, its)
		}
	}
}

func TestAskAnswered(t *testing.T) {
	r := newRig(t, Config{})
	r.on("text Tom", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		switch n {
		case 1:
			out := call("brain", "ask", map[string]any{"question": "Tom Baker or Tom Hill?", "default": "Tom Baker"})
			if !strings.Contains(out, "End your turn") || !strings.Contains(out, "Mon 08:30") {
				t.Errorf("ask said %q", out)
			}
			if out := call("brain", "ask", map[string]any{"question": "again?"}); !strings.HasPrefix(out, "ERROR") {
				t.Errorf("second ask accepted: %q", out)
			}
			if out := call("brain", "finish", map[string]any{"summary": "x"}); !strings.HasPrefix(out, "ERROR") {
				t.Errorf("finish while asking accepted: %q", out)
			}
		case 2:
			if !strings.Contains(text, "Hill") || strings.Contains(text, "<asking") {
				t.Errorf("turn 2: %s", text)
			}
			call("brain", "note", map[string]any{"kind": "tell", "text": "Texted Tom Hill."})
			call("brain", "finish", map[string]any{"summary": "texted"})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "text Tom I'm late"})
	n := r.Notes()
	if len(n) != 1 || n[0].Kind != front.NoteAsk || n[0].Default != "Tom Baker" || !n[0].Expires.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("ask note = %+v", n)
	}
	if s := r.session(t, "J1"); s.State != StateWaiting || s.Question == nil {
		t.Fatalf("session = %+v", s)
	}
	if env := r.eng.turns["J1"][0]; strings.Contains(env, "<asking") {
		t.Fatalf("first envelope already asking: %s", env)
	}
	r.clock.Advance(5 * time.Minute)
	r.task(t, front.Task{Thread: "J1", Text: "Tom Hill"})
	ends := r.of("brain.ask_end")
	if len(ends) != 1 || data(t, ends[0])["outcome"] != "answered" {
		t.Fatalf("ask_end = %+v", ends)
	}
	if s := r.session(t, "J1"); s.State != StateDone || s.Turns != 2 {
		t.Fatalf("session = %+v", s)
	}
	// The answered question no longer expires.
	if _, ok := r.sup.NextDue(); ok {
		t.Fatal("something still due")
	}
}

func TestAskExpiry(t *testing.T) {
	for _, tc := range []struct {
		name, urgency, def string
		wait               int
		after              time.Duration
		want               string
	}{
		{"high with default", "high", "Tom Baker", 0, 10 * time.Minute, "Go with your default (Tom Baker)"},
		{"normal", "", "", 0, 30 * time.Minute, "Drop what needed the answer"},
		{"low", "low", "Saturday", 0, 24 * time.Hour, "Go with your default (Saturday)"},
		{"own deadline", "low", "", 90, 90 * time.Minute, "Drop what needed the answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, Config{})
			r.on("which", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
				if n == 1 {
					args := map[string]any{"question": "which one?", "urgency": tc.urgency, "default": tc.def}
					if tc.wait > 0 {
						args["wait_minutes"] = tc.wait
					}
					call("brain", "ask", args)
					return
				}
				if !strings.Contains(text, tc.want) || !strings.Contains(text, `origin="schedule"`) {
					t.Errorf("expiry wake: %s", text)
				}
				call("brain", "note", map[string]any{"kind": "tell", "text": "Went ahead."})
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "which"})
			r.advance(t, tc.after-time.Second)
			if s := r.session(t, "J1"); s.Turns != 1 || s.Question == nil {
				t.Fatalf("expired early: %+v", s)
			}
			r.advance(t, time.Second)
			s := r.session(t, "J1")
			if s.Turns != 2 || s.Question != nil || s.State != StateDone {
				t.Fatalf("session = %+v", s)
			}
			ends := r.of("brain.ask_end")
			if len(ends) != 1 || data(t, ends[0])["outcome"] != "expired" || data(t, ends[0])["default"] != tc.def {
				t.Fatalf("ask_end = %+v", ends)
			}
		})
	}
}

func TestAskWaitConfig(t *testing.T) {
	r := newRig(t, Config{AskWait: map[string]time.Duration{UrgencyHigh: 5 * time.Minute}})
	r.on("x", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "ask", map[string]any{"question": "now?", "urgency": "high"})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "x"})
	if n := r.Notes(); len(n) != 1 || !n[0].Expires.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("notes = %+v", n)
	}
	if _, err := New(Config{Engine: r.eng, AskWait: map[string]time.Duration{"urgent": time.Minute}}); err == nil {
		t.Fatal("unknown urgency accepted")
	}
}

func TestStandingRequest(t *testing.T) {
	r := newRig(t, Config{})
	r.on("parcel", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		switch n {
		case 1:
			call("brain", "watch_state", map[string]any{"name": "home.away", "condition": "= true", "note": "remind about the parcel"})
		case 2:
			if !strings.Contains(text, `origin="state"`) || !strings.Contains(text, `note="remind about the parcel"`) {
				t.Errorf("wake: %s", text)
			}
			call("brain", "note", map[string]any{"kind": "tell", "urgency": "high", "text": "Take the parcel."})
			call("brain", "finish", map[string]any{"summary": "reminded"})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "when I leave home, remind me about the parcel"})
	if s := r.session(t, "J1"); s.State != StateIdle || len(s.Watches) != 1 {
		t.Fatalf("session = %+v", s)
	}
	r.sup.OnState(State{Name: "home.away", Value: "false"}, State{Name: "home.away", Value: "false", Since: t0})
	r.quiet(t)
	r.sup.OnState(State{Name: "home.away", Value: "false"}, State{Name: "home.away", Value: "true", Since: t0.Add(4 * time.Hour)})
	r.quiet(t)
	s := r.session(t, "J1")
	if s.State != StateDone || s.Turns != 2 || len(s.Watches) != 0 {
		t.Fatalf("session = %+v", s)
	}
	var events []string
	for _, it := range r.of("brain.hold") {
		events = append(events, data(t, it)["event"].(string))
	}
	if strings.Join(events, ",") != "added,fired" {
		t.Fatalf("hold events = %v", events)
	}
}

func TestBurstAndRouting(t *testing.T) {
	r := newRig(t, Config{})
	r.on("backups", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "subscribe", map[string]any{"subject": "evt.backup.*.failed", "repeat": true, "note": "tell if one fails"})
			return
		}
		if c := strings.Count(text, "<wake "); c != 3 {
			t.Errorf("turn %d has %d wakes", n, c)
		}
	})
	r.on("door", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "subscribe", map[string]any{"subject": "evt.home.>", "filter": map[string]any{"door": "back"}, "note": "back door"})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "watch the backups"})
	r.task(t, front.Task{Thread: "J2", New: true, Text: "tell me if the back door opens"})
	r.sup.Batch(func() {
		for _, h := range []string{"nas", "pc", "phone"} {
			r.sup.OnEvent(Event{Subject: "evt.backup." + h + ".failed", Data: map[string]any{"host": h}})
		}
		r.sup.OnEvent(Event{Subject: "evt.backup.nas.ok"})
		r.sup.OnEvent(Event{Subject: "evt.home.door.opened", Data: map[string]any{"door": "front"}})
	})
	r.quiet(t)
	if s := r.session(t, "J1"); s.Turns != 2 || len(s.Subs) != 1 {
		t.Fatalf("J1 = %+v", s)
	}
	if s := r.session(t, "J2"); s.Turns != 1 {
		t.Fatalf("J2 woken by the front door: %+v", s)
	}
	if err := r.sup.Wake(Wake{Subject: "evt.nothing.here"}); err == nil || len(r.of("brain.unrouted")) != 1 {
		t.Fatal("unrouted wake not reported")
	}
}

func TestRoutines(t *testing.T) {
	r := newRig(t, Config{Routines: []Routine{
		{ID: "brief", Cron: "30 8 * * 1-5", Description: "morning brief"},
		{ID: "parcel", Subject: "evt.parcel.delivered", Description: "say what came"},
		{ID: "leave", State: "home.away", Cond: "= true", Description: "check the doors"},
	}})
	r.on("morning brief", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "via": "voice", "text": "Snow until noon."})
	})
	r.advance(t, 29*time.Minute)
	if len(r.sup.Sessions()) != 0 {
		t.Fatal("brief before 08:30")
	}
	r.advance(t, time.Minute) // 08:30 Vilnius
	r.sup.OnEvent(Event{Subject: "evt.parcel.delivered", Data: map[string]any{"carrier": "DHL"}})
	r.sup.OnState(State{Name: "home.away", Value: "false"}, State{Name: "home.away", Value: "true"})
	r.quiet(t)
	got := map[string]SessionView{}
	for _, s := range r.sup.Sessions() {
		got[s.Routine] = s
	}
	if len(got) != 3 || got["brief"].State != StateDone || got["parcel"].Origin != OriginRoutine {
		t.Fatalf("sessions = %+v", got)
	}
	if n := r.Notes(); len(n) != 1 || n[0].Via != "voice" {
		t.Fatalf("notes = %+v", n)
	}
	if _, err := New(Config{Engine: r.eng, Routines: []Routine{{ID: "x", Description: "y"}}}); err == nil {
		t.Fatal("routine without a trigger accepted")
	}
}

func TestTimers(t *testing.T) {
	r := newRig(t, Config{})
	r.on("fuel", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		switch n {
		case 1:
			out := call("brain", "wake_at", map[string]any{"in_minutes": 120, "note": "check fuel"})
			if !strings.Contains(out, "10:00") {
				t.Errorf("wake_at said %s", out)
			}
			if out := call("brain", "wake_at", map[string]any{"at": "2026-12-14 07:00"}); !strings.HasPrefix(out, "ERROR") {
				t.Errorf("past time accepted: %s", out)
			}
			call("brain", "wake_at", map[string]any{"cron": "0 9 * * *", "note": "daily"})
		case 2:
			if !strings.Contains(text, `note="daily"`) {
				t.Errorf("turn 2: %s", text)
			}
		case 3:
			if !strings.Contains(text, `note="check fuel"`) {
				t.Errorf("turn 3: %s", text)
			}
			call("brain", "note", map[string]any{"kind": "tell", "text": "Fuel is at 25 percent."})
			call("brain", "finish", map[string]any{"summary": "checked"})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "check the fuel in two hours"})
	r.advance(t, time.Hour) // 09:00: the cron timer
	r.advance(t, time.Hour) // 10:00: the one-off
	s := r.session(t, "J1")
	if s.Turns != 3 || s.State != StateDone {
		t.Fatalf("session = %+v", s)
	}
	var dropped int
	for _, it := range r.of("brain.hold") {
		if data(t, it)["event"] == "dropped" {
			dropped++
		}
	}
	if dropped != 1 { // the repeating timer, at finish
		t.Fatalf("dropped = %d", dropped)
	}
}

func TestRunFiresOnTheClock(t *testing.T) {
	r := newRig(t, Config{})
	r.on("later", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "wake_at", map[string]any{"in_minutes": 15, "note": "now"})
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go r.sup.Run(ctx)
	r.task(t, front.Task{Thread: "J1", New: true, Text: "later"})
	if err := r.clock.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(15 * time.Minute)
	// Run ticks on its own goroutine: wait for the turn it starts. Another
	// goroutine's waiter can satisfy AwaitWaiters before Run has set its
	// own, which then counts from the advanced time: keep the clock moving.
	for r.session(t, "J1").Turns < 2 {
		if ctx.Err() != nil {
			t.Fatal("timer never fired")
		}
		time.Sleep(10 * time.Millisecond)
		r.clock.Advance(time.Minute)
	}
	r.quiet(t)
}

func TestFinishGuards(t *testing.T) {
	r := newRig(t, Config{})
	r.on("text Tom", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if out := call("brain", "finish", map[string]any{"summary": "texted"}); !strings.HasPrefix(out, "ERROR") {
			t.Errorf("finish without a note accepted: %q", out)
		}
		call("brain", "note", map[string]any{"kind": "tell", "text": "Texted Tom."})
		call("brain", "finish", map[string]any{"summary": "texted"})
	})
	r.on("play", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Playing."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "text Tom I'm late"})
	r.task(t, front.Task{Thread: "J2", New: true, Text: "play something"})
	if s := r.session(t, "J1"); s.State != StateDone {
		t.Errorf("J1 = %+v", s)
	}
	if s := r.session(t, "J2"); s.State != StateDone {
		t.Errorf("J2 not ended: %+v", s)
	}
	ends := r.of("brain.end")
	if len(ends) != 2 || data(t, ends[0])["auto"] != false || data(t, ends[1])["auto"] != true {
		t.Fatalf("ends = %+v", ends)
	}
	if len(r.of("brain.problem")) != 1 {
		t.Fatalf("refused finish not recorded: %+v", r.of("brain.problem"))
	}
}

func TestFinishedThreadReopens(t *testing.T) {
	r := newRig(t, Config{})
	r.on("plumber", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "note", map[string]any{"kind": "tell", "text": "I'll pass it on when it comes."})
		}
		if n == 2 {
			call("brain", "note", map[string]any{"kind": "tell", "text": "The quote is 420 euros."})
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "tell me the plumber's quote when it comes"})
	if s := r.session(t, "J1"); s.State != StateDone {
		t.Fatalf("not ended: %+v", s)
	}
	if err := r.sup.Wake(Wake{Thread: "J1", Text: "Quote: 420 euros"}); err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
	if s := r.session(t, "J1"); s.State != StateDone || s.Turns != 2 || s.Notes != 2 {
		t.Fatalf("after the API wake: %+v", s)
	}
}

func TestErrors(t *testing.T) {
	r := newRig(t, Config{})
	if err := r.sup.Task(front.Task{New: true, Text: "x"}); err == nil {
		t.Error("new task without a thread accepted")
	}
	if err := r.sup.Task(front.Task{Thread: "nope", Text: "x"}); err == nil {
		t.Error("unknown thread accepted")
	}
	r.on("bad", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		for _, c := range []struct {
			tool string
			args map[string]any
		}{
			{"note", map[string]any{"kind": "ask", "text": "x"}},
			{"note", map[string]any{"kind": "tell", "urgency": "urgent", "text": "x"}},
			{"note", map[string]any{"kind": "tell", "via": "fax", "text": "x"}},
			{"watch_state", map[string]any{"name": "a", "condition": "!="}},
			{"wake_at", map[string]any{"in_minutes": 5, "cron": "* * * * *"}},
			{"cancel", map[string]any{"id": "sub9"}},
		} {
			if out := call("brain", c.tool, c.args); !strings.HasPrefix(out, "ERROR") {
				t.Errorf("%s %v accepted: %s", c.tool, c.args, out)
			}
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "bad"})
	// Only the runtime's word that the job stopped: it was rescued once and
	// still said nothing.
	if n := r.Notes(); len(n) != 1 || !strings.Contains(n[0].Text, "stopped without a result") {
		t.Fatalf("notes %+v: a refused note was sent, or the stop wasn't", n)
	}
}

func TestNotesGoAtTurnEnd(t *testing.T) {
	r := newRig(t, Config{})
	r.on("two", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Found two flights."})
		if got := len(r.Notes()); got != 0 {
			t.Errorf("a tell went before the turn ended: %d notes", got)
		}
		call("brain", "ask", map[string]any{"question": "Morning or evening?", "urgency": "high"})
		if got := len(r.Notes()); got != 2 {
			t.Errorf("the question did not go at once with the tell before it: %d notes", got)
		}
		call("brain", "note", map[string]any{"kind": "tell", "text": "Prices may change."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "two flights"})
	n := r.Notes()
	if len(n) != 3 || n[0].Kind != front.NoteTell || n[1].Kind != front.NoteAsk || n[2].Text != "Prices may change." {
		t.Fatalf("notes = %+v", n)
	}
}

func TestMCPProblems(t *testing.T) {
	r := newRig(t, Config{})
	r.eng.mcp = []string{"orbit: failed"}
	r.on("look", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "note", map[string]any{"kind": "tell", "text": "Could not reach the reminders."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "look"})
	probs := r.of("brain.problem")
	if len(probs) != 1 {
		t.Fatalf("problems = %+v", probs)
	}
	d := probs[0].Data.(map[string]any)
	if got, _ := d["mcp"].([]string); len(got) != 1 || got[0] != "orbit: failed" || probs[0].Thread != "J1" {
		t.Errorf("problem = %+v", probs[0])
	}
}

// TestServices: every session gets all the brain's servers, and its
// envelope names them.
func TestServices(t *testing.T) {
	r := newRig(t, Config{MCP: []string{"orbit", "pulse", "playhead"}})
	r.task(t, front.Task{New: true, Thread: "th-m", Text: "play something calm"})
	r.eng.mu.Lock()
	defer r.eng.mu.Unlock()
	for _, s := range r.eng.starts {
		if len(s.Deny) != 0 && !strings.Contains(s.Thread, "-advice-") {
			t.Errorf("session %s denied %q", s.Thread, s.Deny)
		}
	}
	if env := strings.Join(r.eng.turns["th-m"], ""); !strings.Contains(env, `services="orbit pulse playhead"`) || strings.Contains(env, "ability") {
		t.Errorf("envelope: %s", env)
	}
}
