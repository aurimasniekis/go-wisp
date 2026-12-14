// Package playground runs operators' assistants for the console's
// playground page (docs/console.md, "Playground"): the page plays the
// gateways, sending messages, status changes and calls, and gets the
// deliveries back instead of Telegram or the desktop. Its conversations are
// flagged playground.
package playground

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/status"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Config configures a Manager.
type Config struct {
	DB *store.DB
	// Items is the database item sink the playground's trackers write to.
	Items  trace.Sink
	Lookup assistant.Lookup
	// Start replaces assistant.Start (tests).
	Start func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error)
	Log   *slog.Logger
}

// Manager runs at most one playground assistant per operator.
type Manager struct {
	cfg  Config
	mu   sync.Mutex
	runs map[string]*Run
}

// New returns a Manager.
func New(cfg Config) *Manager {
	if cfg.Start == nil {
		cfg.Start = assistant.Start
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Manager{cfg: cfg, runs: map[string]*Run{}}
}

// Info describes a running playground.
type Info struct {
	Operator  string    `json:"operator"`
	Brain     bool      `json:"brain" doc:"Whether the brain runs; without it tasks are only shown"`
	StartedAt time.Time `json:"started_at"`
	Sources   []string  `json:"sources"`
	// MCP lists the MCP servers brain sessions get: they are the
	// operator's real ones.
	MCP    []string          `json:"mcp,omitempty"`
	Status map[string]string `json:"status" doc:"The status fields set directly"`
	// Computed holds the fields computed from states and events
	// (ComputedFields names them all, set or not).
	Computed       map[string]string `json:"computed"`
	ComputedFields []string          `json:"computed_fields"`
	Live           []string          `json:"live"`
	States         map[string]string `json:"states" doc:"The Pulse states set from the page, as text"`
}

// Run is one operator's playground assistant.
type Run struct {
	a       *assistant.Assistant
	tracker *conversation.Tracker
	stop    context.CancelFunc
	started time.Time
	brain   bool

	turn sync.Mutex // one turn at a time, as a gateway would
	mu   sync.Mutex
	st   front.Status
	live map[string]bool
	sts  map[string]string // Pulse states set from the page
	evs  []Event
	seq  int64
	wake chan struct{}
}

// Start starts an operator's playground, or returns the running one. The
// stored setup is read now: start it again to pick up changes.
func (m *Manager) Start(ctx context.Context, operator string, withBrain bool) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[operator]; r != nil {
		return r.info(), nil
	}
	d, err := setup.Load(ctx, m.cfg.DB)
	if err != nil {
		return Info{}, err
	}
	if operator == "" && len(d.Operators) > 0 {
		operator = d.Operators[0].ID
		if r := m.runs[operator]; r != nil {
			return r.info(), nil
		}
	}
	tr, err := conversation.New(ctx, conversation.Config{DB: m.cfg.DB, Next: m.cfg.Items, Settings: d.Conversations, Playground: true, Log: m.cfg.Log})
	if err != nil {
		return Info{}, err
	}
	r := &Run{tracker: tr, started: time.Now(), live: map[string]bool{}, sts: map[string]string{}, wake: make(chan struct{}), st: front.Status{}}
	a, err := m.cfg.Start(ctx, d, assistant.Options{Operator: operator, Sink: tr, Brain: withBrain, Deliver: r.delivered,
		Lookup: m.cfg.Lookup, Log: m.cfg.Log})
	if err != nil {
		tr.Close()
		return Info{}, apperr.Wrap(apperr.CodeInvalid, err, "the playground for %q did not start: %v", or(operator, "the first operator"), err)
	}
	r.a, r.brain = a, a.Brain() != nil
	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	r.stop = stop
	go tr.Run(runCtx, time.Minute)
	m.runs[a.Operator.ID] = r
	return r.info(), nil
}

// Get returns an operator's running playground.
func (m *Manager) Get(operator string) (*Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[operator]
	if r == nil {
		return nil, apperr.New(apperr.CodeNotFound, "no playground runs for %q: start it first", operator)
	}
	return r, nil
}

// List describes the running playgrounds.
func (m *Manager) List() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Info{}
	for _, r := range m.runs {
		out = append(out, r.info())
	}
	return out
}

// Stop stops an operator's playground.
func (m *Manager) Stop(operator string) error {
	m.mu.Lock()
	r := m.runs[operator]
	delete(m.runs, operator)
	m.mu.Unlock()
	if r == nil {
		return apperr.New(apperr.CodeNotFound, "no playground runs for %q", operator)
	}
	return r.close()
}

// Close stops every playground.
func (m *Manager) Close() error {
	m.mu.Lock()
	runs := m.runs
	m.runs = map[string]*Run{}
	m.mu.Unlock()
	var errs []error
	for _, r := range runs {
		errs = append(errs, r.close())
	}
	return errors.Join(errs...)
}

func (r *Run) close() error {
	r.stop()
	err := r.a.Close()
	r.tracker.Close()
	r.mu.Lock()
	close(r.wake)
	r.wake = nil
	r.mu.Unlock()
	return err
}

func (r *Run) info() Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	in := Info{Operator: r.a.Operator.ID, Brain: r.brain, StartedAt: r.started, Status: map[string]string{}, Live: []string{}, States: map[string]string{}}
	for _, s := range r.a.Catalog.Sources {
		in.Sources = append(in.Sources, s.ID)
	}
	if r.brain {
		in.MCP = r.a.Data.Brain.MCP
	}
	for k, v := range r.st {
		in.Status[k] = v
	}
	for s, on := range r.live {
		if on {
			in.Live = append(in.Live, s)
		}
	}
	for k, v := range r.sts {
		in.States[k] = v
	}
	_, in.Computed = r.a.Status()
	in.ComputedFields = append([]string{}, r.a.ComputedFields()...)
	return in
}

// --- events ---

// Event is something the page shows: what the page sent (every input is
// recorded, so a page that comes back shows it all again), what a turn
// delivered, the tasks it started (shown only, without the brain) and its
// problems.
type Event struct {
	Seq      int64             `json:"seq"`
	At       time.Time         `json:"at"`
	Kind     string            `json:"kind" enum:"turn,error,input" doc:"input: an event, a state change or a wake, with no Front turn of its own"`
	Turn     string            `json:"turn,omitempty"`
	Cause    string            `json:"cause" enum:"message,status,live,note,event,state,wake" doc:"What started it: the page, or the brain's notes"`
	Message  *MessageView      `json:"message,omitempty" doc:"The operator's message, when a message started the turn"`
	Live     *LiveView         `json:"live,omitempty" doc:"The call that started or ended, when that started the turn"`
	Status   map[string]string `json:"status,omitempty" doc:"The status set, when that started the turn"`
	Input    *InputView        `json:"input,omitempty" doc:"An event, a state change or a wake the page sent"`
	Delivery []DeliveryView    `json:"deliveries"`
	Tasks    []TaskView        `json:"tasks"`
	Problems []string          `json:"problems"`
	Error    string            `json:"error,omitempty"`
}

// MessageView is what the operator said, so a page that comes back shows it
// again.
type MessageView struct {
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Text    string    `json:"text"`
	STTConf float64   `json:"stt_conf,omitempty"`
}

// LiveView is a call starting or ending on a live source.
type LiveView struct {
	Source string `json:"source"`
	Active bool   `json:"active"`
}

// InputView is an event or a state change (for the status, and the brain
// when it runs) or a wake for the brain, as the page sent it.
type InputView struct {
	Subject string         `json:"subject,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
	Name    string         `json:"name,omitempty"`
	From    string         `json:"from,omitempty"`
	Value   string         `json:"value,omitempty"`
	Thread  string         `json:"thread,omitempty"`
	Text    string         `json:"text,omitempty"`
	Error   string         `json:"error,omitempty"`
}

// input records an event, a state change or a wake from the page.
func (r *Run) input(cause string, in InputView) {
	r.event(cause, front.Output{}, nil, func(ev *Event) { ev.Kind, ev.Input = "input", &in })
}

// DeliveryView is a delivery as the page shows it.
type DeliveryView struct {
	Kind   string `json:"kind" enum:"reply,send,call"`
	Target string `json:"target"`
	Re     string `json:"re,omitempty"`
	Note   bool   `json:"note"`
	Text   string `json:"text"`
	Bubble string `json:"bubble,omitempty"`
}

// TaskView is a task as the page shows it.
type TaskView struct {
	Thread  string `json:"thread"`
	New     bool   `json:"new"`
	Ability string `json:"ability,omitempty"`
	Text    string `json:"text"`
	// Ran tells whether the brain took it; without the brain it is only
	// shown.
	Ran bool `json:"ran"`
}

func (r *Run) event(cause string, out front.Output, err error, with func(*Event)) Event {
	ev := Event{At: time.Now(), Kind: "turn", Turn: out.Turn, Cause: cause, Delivery: []DeliveryView{}, Tasks: []TaskView{},
		Problems: append([]string{}, out.Problems...)}
	if with != nil {
		with(&ev)
	}
	if err != nil {
		ev.Kind, ev.Error = "error", err.Error()
	}
	for _, d := range out.Deliveries {
		ev.Delivery = append(ev.Delivery, DeliveryView{Kind: d.Kind, Target: d.Target, Re: d.Re, Note: d.Note, Text: d.Text, Bubble: d.Bubble})
	}
	for _, t := range out.Tasks {
		ev.Tasks = append(ev.Tasks, TaskView{Thread: t.Thread, New: t.New, Ability: t.Ability, Text: t.Text, Ran: r.brain})
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	ev.Seq = r.seq
	r.evs = append(r.evs, ev)
	if len(r.evs) > 500 {
		r.evs = r.evs[len(r.evs)-500:]
	}
	if r.wake != nil {
		close(r.wake)
		r.wake = make(chan struct{})
	}
	return ev
}

// delivered takes the output of the turns the brain's notes cause.
func (r *Run) delivered(out front.Output) { r.event("note", out, nil, nil) }

// Events returns the events after seq, and a channel closed when there are
// more; a nil channel means the run has stopped.
func (r *Run) Events(after int64) ([]Event, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Event
	for _, ev := range r.evs {
		if ev.Seq > after {
			out = append(out, ev)
		}
	}
	return out, r.wake
}

// --- what the page sends ---

var ids ulid.Generator

func (r *Run) handle(ctx context.Context, cause string, in front.Input, with func(*Event)) (Event, error) {
	r.turn.Lock()
	defer r.turn.Unlock()
	out, err := r.a.Handle(ctx, in)
	return r.event(cause, out, err, with), err
}

// Send is the operator saying something on a source.
func (r *Run) Send(ctx context.Context, source, text string, sttConf float64) (Event, error) {
	if _, ok := r.a.Catalog.Source(source); !ok {
		return Event{}, apperr.New(apperr.CodeInvalid, "unknown source %q", source)
	}
	m := MessageView{At: time.Now(), Source: source, Text: text, STTConf: sttConf}
	return r.handle(ctx, "message", front.Input{Msgs: []front.Msg{{ID: "pg-" + ids.New().String(), Source: source, Text: text, STTConf: sttConf}}},
		func(ev *Event) { ev.Message = &m })
}

// SetStatus replaces the operator's status.
func (r *Run) SetStatus(ctx context.Context, st front.Status) (Event, error) {
	if st == nil {
		st = front.Status{}
	}
	// Checked before it is kept: a run that kept a bad status would send it with every turn.
	if err := r.a.Catalog.ValidateStatus(st); err != nil {
		return Event{}, apperr.Wrap(apperr.CodeInvalid, err, "%v", err)
	}
	for k := range st {
		if slices.Contains(r.a.ComputedFields(), k) {
			return Event{}, apperr.New(apperr.CodeInvalid, "status field %q is computed from states and events; it cannot be set directly", k)
		}
	}
	r.mu.Lock()
	r.st = st
	r.mu.Unlock()
	return r.handle(ctx, "status", front.Input{Status: st}, func(ev *Event) { ev.Status = st })
}

// SetLive starts or ends a call on a live source.
func (r *Run) SetLive(ctx context.Context, source string, active bool) (Event, error) {
	src, ok := r.a.Catalog.Source(source)
	if !ok || !src.Live {
		return Event{}, apperr.New(apperr.CodeInvalid, "%q is not a live source", source)
	}
	r.mu.Lock()
	r.live[source] = active
	r.mu.Unlock()
	return r.handle(ctx, "live", front.Input{Live: map[string]bool{source: active}}, func(ev *Event) { ev.Live = &LiveView{Source: source, Active: active} })
}

func (r *Run) brainOrErr() (*brain.Supervisor, error) {
	b := r.a.Brain()
	if b == nil {
		return nil, apperr.New(apperr.CodeConflict, "the brain is off in this playground: start it with the brain")
	}
	return b, nil
}

// Event sends a Pulse event to the brain.
func (r *Run) Event(ctx context.Context, subject string, data map[string]any) error {
	err := r.a.Event(ctx, "pg-"+ids.New().String(), subject, data, time.Now())
	in := InputView{Subject: subject, Data: data}
	if err != nil {
		in.Error = err.Error()
	}
	r.input("event", in)
	return err
}

// State changes a Pulse state for the brain.
func (r *Run) State(ctx context.Context, name string, value any) error {
	text := status.Text(value)
	r.mu.Lock()
	old := r.sts[name]
	r.sts[name] = text
	r.mu.Unlock()
	err := r.a.State(ctx, name, value, time.Now())
	in := InputView{Name: name, From: old, Value: text}
	if err != nil {
		in.Error = err.Error()
	}
	r.input("state", in)
	return err
}

// Wake sends an outside system's message to a brain session.
func (r *Run) Wake(thread, text string) error {
	b, err := r.brainOrErr()
	if err != nil {
		return err
	}
	err = b.Wake(brain.Wake{Thread: thread, Text: text, Origin: brain.OriginAPI})
	in := InputView{Thread: thread, Text: text}
	if err != nil {
		in.Error = err.Error()
	}
	r.input("wake", in)
	return err
}

// Sessions returns the brain's sessions; none without the brain.
func (r *Run) Sessions() []brain.SessionView {
	b := r.a.Brain()
	if b == nil {
		return []brain.SessionView{}
	}
	return b.Sessions()
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
