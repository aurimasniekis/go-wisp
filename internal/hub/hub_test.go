package hub_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/hub"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// frontScript is the Front's model: it answers each turn in order and
// keeps the envelopes it saw.
type frontScript struct {
	mu      sync.Mutex
	answers []string
	sent    []string
}

func (s *frontScript) start(context.Context, string, string) (front.Session, error) { return s, nil }

func (s *frontScript) Turn(_ context.Context, text string) (front.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, text)
	if len(s.answers) == 0 {
		return front.Answer{}, errors.New("front script: no answer left")
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return front.Answer{Raw: a, SessionID: "front-session", Model: "front-model"}, nil
}

func (s *frontScript) Close() error { return nil }

func (s *frontScript) envelopes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// brainEngine runs each brain turn with fn, which calls the session's
// tools.
type brainEngine struct {
	fn func(n int, text string, call func(tool string, args map[string]any) string)
	mu sync.Mutex
	n  map[string]int // turns by thread: a session's process ends between wakes
}

func (e *brainEngine) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	if spec.Servers["brain"] == nil {
		return silent{}, nil // the advisor: it has nothing to say here
	}
	ct, st := mcp.NewInMemoryTransports()
	if _, err := spec.Servers["brain"].Connect(ctx, st, nil); err != nil {
		return nil, err
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fake", Version: "v0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	return &conv{e: e, cs: cs, thread: spec.Thread}, nil
}

type conv struct {
	e      *brainEngine
	cs     *mcp.ClientSession
	thread string
}

func (c *conv) Turn(ctx context.Context, text string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	c.e.mu.Lock()
	c.e.n[c.thread]++
	n := c.e.n[c.thread]
	c.e.mu.Unlock()
	c.e.fn(n, text, func(tool string, args map[string]any) string {
		r, err := c.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return "ERROR: " + err.Error()
		}
		return r.Content[0].(*mcp.TextContent).Text
	})
	return brain.TurnResult{SessionID: "brain-session", Model: "brain-model"}, nil
}

func (c *conv) Close() error { return c.cs.Close() }

// silent is a conversation that answers nothing.
type silent struct{}

func (silent) Turn(context.Context, string, func(brain.ToolCall)) (brain.TurnResult, error) {
	return brain.TurnResult{}, nil
}
func (silent) Close() error { return nil }

type rig struct {
	h     *hub.Hub
	front *frontScript
	items *trace.Mem
	mu    sync.Mutex
	out   []front.Output
}

func newRig(t *testing.T, fn func(n int, text string, call func(string, map[string]any) string), answers ...string) *rig {
	t.Helper()
	return newRigWith(t, func(*hub.Config) {}, fn, answers...)
}

func newRigWith(t *testing.T, set func(*hub.Config), fn func(n int, text string, call func(string, map[string]any) string), answers ...string) *rig {
	t.Helper()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam", Zone: "Europe/Vilnius"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{front: &frontScript{answers: answers}, items: &trace.Mem{}}
	cfg := hub.Config{
		Front:   front.Config{Catalog: c, Persona: p, Operator: o, Start: r.front.start, Sink: r.items},
		Brain:   brain.Config{Engine: &brainEngine{fn: fn, n: map[string]int{}}},
		Deliver: func(out front.Output) { r.mu.Lock(); r.out = append(r.out, out); r.mu.Unlock() },
	}
	set(&cfg)
	r.h, err = hub.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.h.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = r.h.Close()
	})
	return r
}

func (r *rig) say(t *testing.T, text string) front.Output {
	t.Helper()
	out, err := r.h.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "chat-" + text, Source: "web_chat", Text: text}}})
	if err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
	return out
}

func (r *rig) quiet(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := r.h.Quiet(ctx); err != nil {
		t.Fatal("not quiet:", err)
	}
}

func (r *rig) delivered() []front.Delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ds []front.Delivery
	for _, o := range r.out {
		if len(o.Problems) > 0 {
			panic(strings.Join(o.Problems, "; "))
		}
		ds = append(ds, o.Deliveries...)
	}
	return ds
}

func TestQuestionRoundTrip(t *testing.T) {
	r := newRig(t, func(n int, text string, call func(string, map[string]any) string) {
		switch n {
		case 1:
			call("ask", map[string]any{"question": "Lidl or Maxima?", "default": "Lidl"})
		case 2:
			if !strings.Contains(text, "Maxima") {
				t.Errorf("brain turn 2: %s", text)
			}
			call("note", map[string]any{"kind": "tell", "text": "Reminder set: buy milk at Maxima at 18:00."})
			call("finish", map[string]any{"summary": "set"})
		}
	},
		`<reply to="web_chat" re="m1">On it.</reply><task re="m1" ability="reminders">remind Sam at 18:00 to buy milk</task>`,
		`<send to="web_chat" re="n1">Lidl or Maxima? I'll go with Lidl if you don't say.</send>`,
		`<reply to="web_chat" re="m2">Maxima it is.</reply><task re="m2" thread="t1">Maxima</task>`,
		`<send to="web_chat" re="n2">Done: milk at Maxima, six tonight.</send>`,
	)
	out := r.say(t, "remind me to buy milk at six")
	if len(out.Tasks) != 1 || !out.Tasks[0].New {
		t.Fatalf("tasks = %+v", out.Tasks)
	}
	thread := out.Tasks[0].Thread
	if ds := r.delivered(); len(ds) != 1 || !ds[0].Note || !strings.Contains(ds[0].Text, "Lidl or Maxima") {
		t.Fatalf("deliveries = %+v", ds)
	}
	env := r.front.envelopes()[1]
	if !strings.Contains(env, `from="brain" thread="t1" kind="ask"`) || !strings.Contains(env, `default="Lidl"`) {
		t.Fatalf("Front envelope for the question:\n%s", env)
	}
	if s := r.h.Brain().Sessions(); len(s) != 1 || s[0].Thread != thread || s[0].Question == nil {
		t.Fatalf("sessions = %+v", s)
	}

	r.say(t, "Maxima")
	ds := r.delivered()
	if len(ds) != 2 || !strings.Contains(ds[1].Text, "Maxima") {
		t.Fatalf("deliveries = %+v", ds)
	}
	if s := r.h.Brain().Sessions()[0]; s.State != brain.StateDone || s.Turns != 2 {
		t.Fatalf("session = %+v", s)
	}
	// One trace: the Front's and the brain's items, the brain's on the job's thread.
	var asked, answered bool
	for _, it := range r.items.Items() {
		if it.Trace != "me" {
			t.Errorf("item %s in trace %q", it.Type, it.Trace)
		}
		switch it.Type {
		case "brain.note":
			asked = asked || it.Thread == thread
		case "brain.ask_end":
			answered = it.Thread == thread
		}
	}
	if !asked || !answered {
		t.Errorf("items: asked %v, answered %v", asked, answered)
	}
}

// TestWordsKeepTheirTime: the brain gets the operator's words with when they
// were written, however long the Front took over them.
func TestWordsKeepTheirTime(t *testing.T) {
	r := newRig(t, func(_ int, _ string, call func(string, map[string]any) string) {
		call("note", map[string]any{"kind": "hold", "text": "Noted."})
	},
		`<reply to="web_chat" re="m1">Sure.</reply><task re="m1">x</task>`,
		`<none re="n1" why="later"/>`,
	)
	wrote := time.Now().Add(-time.Minute)
	if _, err := r.h.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "w1", Source: "web_chat", Text: "yes", At: wrote}}}); err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
	for _, it := range r.items.Items() {
		if w, ok := it.Data.(brain.Wake); ok {
			if w.Said != "yes" || !w.At.Equal(wrote) {
				t.Fatalf("wake %+v, want the words at %v", w, wrote)
			}
			return
		}
	}
	t.Fatal("no wake")
}

// TestQuestionShown: the brain learns when the Front passed a question on,
// and that it didn't when the Front said nothing.
func TestQuestionShown(t *testing.T) {
	for answer, want := range map[string]bool{
		`<send to="web_chat" re="n1">Lidl or Maxima?</send>`: true,
		`<none re="n1" why="later"/>`:                        false,
	} {
		r := newRig(t, func(_ int, _ string, call func(string, map[string]any) string) {
			call("ask", map[string]any{"question": "Lidl or Maxima?"})
		}, `<reply to="web_chat" re="m1">Sure.</reply><task re="m1">buy milk</task>`, answer)
		r.say(t, "buy milk")
		q := r.h.Brain().Sessions()[0].Question
		if q == nil || !q.Shown.IsZero() != want || want && q.Shown.Before(q.Asked) {
			t.Errorf("%s: question %+v, want shown %v", answer, q, want)
		}
	}
}

// TestQuestionShownBesideAnother: of the notes of one turn, only those the
// Front puts into words were passed on.
func TestQuestionShownBesideAnother(t *testing.T) {
	for answer, want := range map[string]bool{
		`<send to="web_chat" re="n1">The backup is done.</send><none re="n2" why="later"/>`:                        false,
		`<send to="web_chat" re="n1">The backup is done.</send><send to="web_chat" re="n2">Lidl or Maxima?</send>`: true,
	} {
		r := newRig(t, func(_ int, _ string, call func(string, map[string]any) string) {
			call("note", map[string]any{"kind": "tell", "text": "The backup is done."})
			call("ask", map[string]any{"question": "Lidl or Maxima?"})
		}, `<reply to="web_chat" re="m1">Sure.</reply><task re="m1">buy milk</task>`, answer)
		r.say(t, "buy milk")
		if q := r.h.Brain().Sessions()[0].Question; q == nil || !q.Shown.IsZero() != want {
			t.Errorf("%s: question %+v, want shown %v", answer, q, want)
		}
	}
}

func TestNotesInOneTurn(t *testing.T) {
	r := newRig(t, func(n int, text string, call func(string, map[string]any) string) {
		call("note", map[string]any{"kind": "tell", "text": "First."})
		call("note", map[string]any{"kind": "tell", "text": "Second."})
	},
		`<reply to="web_chat" re="m1">Sure.</reply><task re="m1" ability="lookup">two things</task>`,
		`<send to="web_chat" re="n1">First.</send><send to="web_chat" re="n2">Second.</send>`,
	)
	r.say(t, "two things please")
	if n := len(r.front.envelopes()); n != 2 {
		t.Fatalf("front turns = %d, want the two notes in one", n)
	}
	if ds := r.delivered(); len(ds) != 2 {
		t.Fatalf("deliveries = %+v", ds)
	}
}

func TestAnswerReopensFinishedJob(t *testing.T) {
	r := newRig(t, func(_ int, _ string, call func(string, map[string]any) string) {
		call("note", map[string]any{"kind": "hold", "text": "Noted."})
	},
		`<reply to="web_chat" re="m1">Sure.</reply><task re="m1" ability="lookup">x</task>`,
		`<none re="n1" why="later"/>`,
		`<reply to="web_chat" re="m2">Okay.</reply><task re="m2" thread="t1">y</task>`,
		`<none re="n2" why="later"/>`,
	)
	r.say(t, "x")
	// The session ended by itself (nothing held); an answer reopens it.
	if out := r.say(t, "y"); len(out.Problems) != 0 {
		t.Fatalf("problems = %v", out.Problems)
	}
	if s := r.h.Brain().Sessions()[0]; s.Turns != 2 {
		t.Fatalf("session = %+v", s)
	}
}

func TestBadBrainConfig(t *testing.T) {
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	_, err = hub.New(hub.Config{Front: front.Config{Catalog: c, Persona: p, Operator: o, Start: (&frontScript{}).start},
		Deliver: func(front.Output) {}})
	if err == nil {
		t.Fatal("a brain without an engine accepted")
	}
}

// TestAnsweredTasksKeptWhenRetryFails: the first answer says "On it." and
// gives a task; its retry fails and the turn fails with it. The operator has
// read "On it.", so the task goes to the brain with the error.
func TestAnsweredTasksKeptWhenRetryFails(t *testing.T) {
	r := newRig(t, func(n int, _ string, call func(string, map[string]any) string) {
		if n == 1 {
			call("note", map[string]any{"kind": "tell", "text": "Reminder set."})
			call("finish", map[string]any{"summary": "set"})
		}
	},
		`<reply to="web_chat" re="m1">On it.</reply><task re="m1">remind Sam at 18:00 to buy milk</task><reply to="web_chat" re="m9">Not a message.</reply>`,
	)
	out, err := r.h.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "m1", Source: "web_chat", Text: "remind me to buy milk at six"}}})
	if err == nil {
		t.Fatal("the retry failed, but Handle returned no error")
	}
	if len(out.Deliveries) != 1 || !strings.Contains(out.Deliveries[0].Text, "On it.") {
		t.Fatalf("deliveries = %+v", out.Deliveries)
	}
	if len(out.Tasks) != 1 {
		t.Fatalf("tasks = %+v", out.Tasks)
	}
	r.quiet(t)
	s := r.h.Brain().Sessions()
	if len(s) != 1 || s[0].Thread != out.Tasks[0].Thread {
		t.Fatalf("sessions = %+v, want the task's job", s)
	}
	if s[0].Turns != 1 {
		t.Fatalf("the job had %d turns, want 1", s[0].Turns)
	}
}

// TestAnsweredTaskHandedOverOnce: the task of a failed turn reaches the brain
// once, and a later turn adds no second hand-over of it.
func TestAnsweredTaskHandedOverOnce(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	r := newRig(t, func(n int, text string, call func(string, map[string]any) string) {
		mu.Lock()
		seen = append(seen, text)
		mu.Unlock()
		if n == 1 {
			call("note", map[string]any{"kind": "tell", "text": "Reminder set."})
			call("finish", map[string]any{"summary": "set"})
		}
	},
		`<reply to="web_chat" re="m1">On it.</reply><task re="m1">remind Sam at 18:00 to buy milk</task><reply to="web_chat" re="m9">Not a message.</reply>`,
	)
	if _, err := r.h.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "m1", Source: "web_chat", Text: "remind me to buy milk at six"}}}); err == nil {
		t.Fatal("the retry failed, but Handle returned no error")
	}
	r.quiet(t)
	r.front.mu.Lock()
	r.front.answers = append(r.front.answers, `<reply to="web_chat" re="m2">Got it.</reply>`)
	r.front.mu.Unlock()
	if _, err := r.h.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "m2", Source: "web_chat", Text: "thanks"}}}); err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, s := range seen {
		if strings.Contains(s, `<wake origin="front"`) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the brain got the task in %d turns, want 1: %q", n, seen)
	}
}

// TestNoTaskWhenNothingAnswered: a turn whose first answer never came out
// hands over nothing: "On it." was never said.
func TestNoTaskWhenNothingAnswered(t *testing.T) {
	r := newRig(t, func(int, string, func(string, map[string]any) string) {})
	out, err := r.h.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "m1", Source: "web_chat", Text: "remind me to buy milk at six"}}})
	if err == nil {
		t.Fatal("the Front has no answer, but Handle returned no error")
	}
	if len(out.Tasks) != 0 {
		t.Fatalf("tasks = %+v", out.Tasks)
	}
	r.quiet(t)
	if s := r.h.Brain().Sessions(); len(s) != 0 {
		t.Fatalf("sessions = %+v, want none", s)
	}
}

// TestAssign: where a job's answers go is recorded before the brain gets its
// task. When that fails, a kept message's task waits for its gateway, and any
// other's goes to the brain all the same.
func TestAssign(t *testing.T) {
	const answer = `<reply to="web_chat" re="m1">On it.</reply><task re="m1">buy milk</task>`
	failed := errors.New("the disk is full")
	for _, tc := range []struct {
		name string
		err  error
		kept bool
		jobs int
	}{{"recorded", nil, true, 1}, {"failed, kept", failed, true, 0}, {"failed", failed, false, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			var h *hub.Hub
			var got []front.Task
			r := newRigWith(t, func(cfg *hub.Config) {
				cfg.Assign = func(_ context.Context, tasks ...front.Task) error {
					got = append(got, tasks...)
					if n := len(h.Brain().Sessions()); n != 0 {
						t.Errorf("the brain has %d jobs already", n)
					}
					return tc.err
				}
			}, func(int, string, func(string, map[string]any) string) {}, answer)
			h = r.h
			out, err := h.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "w1", Source: "web_chat", Text: "buy milk", Kept: tc.kept}}})
			if waits := tc.err != nil && tc.kept; errors.Is(err, front.ErrNotStored) != waits || !waits && err != nil {
				t.Fatalf("err = %v", err)
			}
			if len(got) != 1 || got[0].Source != "web_chat" || got[0].Re != "w1" {
				t.Errorf("assigned %+v", got)
			}
			if n := len(h.Brain().Sessions()); n != tc.jobs {
				t.Errorf("%d jobs, want %d", n, tc.jobs)
			}
			if told := len(out.Problems) > 0; told != (tc.err != nil && !tc.kept) {
				t.Errorf("problems %q", out.Problems)
			}
			r.quiet(t)
		})
	}
}
