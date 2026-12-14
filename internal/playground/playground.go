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
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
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

// Manager keeps one playground assistant running per operator: started with
// wisp serve (StartAll), rebuilt when the configuration changes (Reload),
// with the operator's event log kept across restarts.
type Manager struct {
	cfg    Config
	mu     sync.Mutex
	runs   map[string]*Run
	logs   map[string]*opLog
	brains map[string]bool // whether each operator's run should have the brain
	closed bool
}

// opLog is an operator's events, kept across restarts: the page follows one
// stream whatever the run.
type opLog struct {
	mu   sync.Mutex
	evs  []Event
	seq  int64
	wake chan struct{}
}

func (l *opLog) add(ev Event) Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	ev.Seq = l.seq
	l.evs = append(l.evs, ev)
	if len(l.evs) > 500 {
		l.evs = l.evs[len(l.evs)-500:]
	}
	if l.wake != nil {
		close(l.wake)
		l.wake = make(chan struct{})
	}
	return ev
}

func (l *opLog) after(after int64) ([]Event, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Event
	for _, ev := range l.evs {
		if ev.Seq > after {
			out = append(out, ev)
		}
	}
	return out, l.wake
}

func (l *opLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.wake != nil {
		close(l.wake)
		l.wake = nil
	}
}

// New returns a Manager.
func New(cfg Config) *Manager {
	if cfg.Start == nil {
		cfg.Start = assistant.Start
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Manager{cfg: cfg, runs: map[string]*Run{}, logs: map[string]*opLog{}, brains: map[string]bool{}}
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
	log  *opLog
}

// Start starts an operator's playground, or returns the running one; a run
// with the brain on when off was asked (or the other way) is restarted.
func (m *Manager) Start(ctx context.Context, operator string, withBrain bool) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if operator == "" {
		d, err := setup.Load(ctx, m.cfg.DB)
		if err != nil {
			return Info{}, err
		}
		if len(d.Operators) == 0 {
			return Info{}, apperr.New(apperr.CodeInvalid, "there is no operator")
		}
		operator = d.Operators[0].ID
	}
	if r := m.runs[operator]; r != nil && m.brains[operator] == withBrain {
		return r.info(), nil
	}
	m.brains[operator] = withBrain
	why := "the brain was switched " + map[bool]string{true: "on", false: "off"}[withBrain]
	if m.runs[operator] == nil {
		why = ""
	}
	r, err := m.restart(ctx, operator, why)
	if err != nil {
		return Info{}, err
	}
	return r.info(), nil
}

// StartAll starts a playground for every operator in the setup, so the page
// is ready (and the Front's session warm) before the first message.
func (m *Manager) StartAll(ctx context.Context) error {
	d, err := setup.Load(ctx, m.cfg.DB)
	if err != nil {
		return err
	}
	var errs []error
	for _, o := range d.Operators {
		m.mu.Lock()
		if m.runs[o.ID] == nil && !m.closed {
			_, err = m.restart(ctx, o.ID, "")
			errs = append(errs, err)
		}
		m.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Reload rebuilds every running playground from the stored setup, keeping
// each operator's log, status and states; the Front starts a new session.
func (m *Manager) Reload(ctx context.Context, why string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for _, op := range slices.Sorted(maps.Keys(m.runs)) {
		if _, err := m.restart(ctx, op, why); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Restart rebuilds one operator's playground.
func (m *Manager) Restart(ctx context.Context, operator, why string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.restart(ctx, operator, why)
	if err != nil {
		return Info{}, err
	}
	return r.info(), nil
}

// Affects reports whether a change means the playgrounds should be rebuilt:
// a configuration resource of one of kinds, a published prompt or a secret.
func Affects(c changefeed.Change, kinds []string) bool {
	switch c.Type {
	case "prompt":
		return c.Action == "published" || c.Action == changefeed.Created
	case "secret":
		return true
	default:
		return slices.Contains(kinds, c.Type)
	}
}

func (m *Manager) logFor(operator string) *opLog {
	l := m.logs[operator]
	if l == nil {
		l = &opLog{wake: make(chan struct{})}
		m.logs[operator] = l
	}
	return l
}

// Events returns an operator's events after seq, and a channel closed when
// there are more; a nil channel means the playground is shut down.
func (m *Manager) Events(operator string, after int64) ([]Event, <-chan struct{}) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil
	}
	l := m.logFor(operator)
	m.mu.Unlock()
	return l.after(after)
}

// restart replaces an operator's run (or starts the first) with one built
// from the stored setup; the caller holds m.mu. The status set directly and
// the states set from the page carry over; calls end.
func (m *Manager) restart(ctx context.Context, operator, why string) (*Run, error) {
	if m.closed {
		return nil, apperr.New(apperr.CodeUnavailable, "the playground is shut down")
	}
	prev := m.runs[operator]
	if prev != nil {
		delete(m.runs, operator)
		if err := prev.close(); err != nil {
			m.cfg.Log.Warn("playground: stop", "operator", operator, "err", err)
		}
	}
	d, err := setup.Load(ctx, m.cfg.DB)
	if err != nil {
		return nil, err
	}
	tr, err := conversation.New(ctx, conversation.Config{DB: m.cfg.DB, Next: m.cfg.Items, Settings: d.Conversations, Playground: true, Log: m.cfg.Log})
	if err != nil {
		return nil, err
	}
	l := m.logFor(operator)
	r := &Run{tracker: tr, started: time.Now(), live: map[string]bool{}, sts: map[string]string{}, st: front.Status{}, log: l}
	a, err := m.cfg.Start(ctx, d, assistant.Options{Operator: operator, Sink: tr, Brain: m.brains[operator], Deliver: r.delivered,
		Lookup: m.cfg.Lookup, Log: m.cfg.Log})
	if err != nil {
		tr.Close()
		l.add(Event{At: time.Now(), Kind: "system", Cause: "restart", Note: "did not start: " + err.Error(), Delivery: []DeliveryView{}, Tasks: []TaskView{}, Problems: []string{}})
		return nil, apperr.Wrap(apperr.CodeInvalid, err, "the playground for %q did not start: %v", operator, err)
	}
	r.a, r.brain = a, a.Brain() != nil
	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	r.stop = stop
	go tr.Run(runCtx, time.Minute)
	m.runs[operator] = r
	if prev != nil {
		prev.mu.Lock()
		st, sts := maps.Clone(prev.st), maps.Clone(prev.sts)
		prev.mu.Unlock()
		for name, text := range sts {
			if err := a.State(ctx, name, status.Parse(text), time.Now()); err == nil {
				r.sts[name] = text
			}
		}
		if len(st) > 0 {
			if _, err := a.Handle(ctx, front.Input{Status: st}); err == nil {
				r.st = st
			}
		}
	}
	if why != "" {
		l.add(Event{At: time.Now(), Kind: "system", Cause: "restart", Note: why, Delivery: []DeliveryView{}, Tasks: []TaskView{}, Problems: []string{}})
	}
	return r, nil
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

// Close stops every playground and ends the event streams.
func (m *Manager) Close() error {
	m.mu.Lock()
	runs, logs := m.runs, m.logs
	m.runs, m.logs, m.closed = map[string]*Run{}, map[string]*opLog{}, true
	m.mu.Unlock()
	var errs []error
	for _, r := range runs {
		errs = append(errs, r.close())
	}
	for _, l := range logs {
		l.close()
	}
	return errors.Join(errs...)
}

func (r *Run) close() error {
	r.stop()
	err := r.a.Close()
	r.tracker.Close()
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
	Kind     string            `json:"kind" enum:"turn,error,input,system" doc:"input: an event, a state change or a wake, with no Front turn of its own; system: the playground restarted"`
	Turn     string            `json:"turn,omitempty"`
	Cause    string            `json:"cause" enum:"message,status,live,note,event,state,wake,restart" doc:"What started it: the page, the brain's notes, or a restart"`
	Note     string            `json:"note,omitempty" doc:"Why the playground restarted"`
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
	return r.log.add(ev)
}

// delivered takes the output of the turns the brain's notes cause.
func (r *Run) delivered(out front.Output) { r.event("note", out, nil, nil) }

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
