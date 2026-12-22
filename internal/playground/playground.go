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
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/status"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// Config configures a Manager.
type Config struct {
	DB *store.DB
	// Items is the database item sink the playground's trackers write to.
	Items  trace.Sink
	Lookup assistant.Lookup
	// SecretCheck goes to the assistants with Lookup.
	SecretCheck assistant.SecretCheck
	// Start replaces assistant.Start (tests).
	Start func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error)
	// Voice speaks replies on sources with spoken output; nil leaves them
	// as text, with a notice.
	Voice *voice.Holder
	// Workers gives the brain's sessions workers; nil gives them none.
	Workers brain.Workers
	// Attachments are the files operators send, for the brain's
	// attachment tool; nil gives it none.
	Attachments brain.Attachments
	// Memory keeps the operators' memory: a playground reads it, and what
	// is said there never goes into it. Nil gives it none.
	Memory *memory.Service
	Log    *slog.Logger
}

// Manager keeps one playground assistant running per operator, started with
// wisp serve (StartAll). Each has one Front session until it is cleared
// (Clear), which saves its conversations and starts afresh from the stored
// setup; a configuration change only marks it changed (Changed).
type Manager struct {
	cfg    Config
	mu     sync.Mutex
	runs   map[string]*Run
	logs   map[string]*opLog
	brains map[string]bool // whether each operator's run should have the brain
	closed bool
}

// opLog is an operator's events, kept while wisp runs: the page follows one
// stream whatever the run. Its numbers go on over a clear and a new run, and
// start above those of the wisp before it.
type opLog struct {
	mu    sync.Mutex
	evs   []Event
	start int64 // the numbers come after it: the log's beginning, in Unix milliseconds
	seq   int64 // the last number given out
	wake  chan struct{}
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

// reset drops the events (the sequence goes on, so a page that follows
// sees what comes next).
func (l *opLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.evs = nil
}

func (l *opLog) after(after int64) ([]Event, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// A number not given yet is from before a restart with the clock set back.
	if after > l.seq {
		after = 0
	}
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
	Changed        string            `json:"changed,omitempty" doc:"Why the stored setup differs from the one it runs; clearing picks it up"`
}

// Run is one operator's playground assistant.
type Run struct {
	operator string
	voice    *voice.Holder
	a        *assistant.Assistant
	tracker  *conversation.Tracker
	stop     context.CancelFunc
	started  time.Time
	brain    bool

	turn sync.Mutex // one turn at a time, as a gateway would
	mu   sync.Mutex
	st   front.Status
	live map[string]bool
	sts  map[string]string // Pulse states set from the page
	log  *opLog
	// changed says why the setup changed since the run started; empty when
	// it runs the stored setup.
	changed string
}

// Start starts an operator's playground, or returns the running one; asking
// for the brain on when it is off (or the other way) clears it.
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
	why := ""
	if m.runs[operator] != nil {
		why = "the brain was switched " + map[bool]string{true: "on", false: "off"}[withBrain]
	}
	r, err := m.rebuild(ctx, operator, why)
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
			_, err = m.rebuild(ctx, o.ID, "")
			errs = append(errs, err)
		}
		m.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Changed marks the running playgrounds as built from an older setup: the
// session goes on, and the chat says that clearing it picks the change up.
func (m *Manager) Changed(why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, op := range slices.Sorted(maps.Keys(m.runs)) {
		r := m.runs[op]
		r.mu.Lock()
		first := r.changed == ""
		r.changed = why
		r.mu.Unlock()
		if first {
			r.log.add(Event{At: time.Now(), Kind: "system", Cause: "setup", Note: why + ": clear the playground to use it",
				Delivery: []DeliveryView{}, Tasks: []TaskView{}, Problems: []string{}})
		}
	}
}

// Clear saves an operator's playground conversations (ends them), empties
// its log and starts it again from the stored setup with a new Front
// session; the status and states set from the page carry over.
func (m *Manager) Clear(ctx context.Context, operator string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.rebuild(ctx, operator, "cleared")
	if err != nil {
		return Info{}, err
	}
	return r.info(), nil
}

// Affects reports whether a change means the playgrounds run an older setup:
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
		// Unix milliseconds: exact as a JavaScript number.
		now := time.Now().UnixMilli()
		l = &opLog{start: now, seq: now, wake: make(chan struct{})}
		m.logs[operator] = l
	}
	return l
}

// Since returns where an operator's event numbers start. It differs after a
// restart of wisp, whose log is a new one; 0 once the playground is shut down.
func (m *Manager) Since(operator string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0
	}
	return m.logFor(operator).start
}

// Events returns an operator's events after seq (all it keeps for a number
// not given yet), and a channel closed when there are more; a nil channel
// means the playground is shut down.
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

// forever is how long a playground conversation may be quiet: it lasts
// until the playground is cleared.
const forever = 100 * 365 * 24 * time.Hour

// rebuild replaces an operator's run (or starts the first) with one built
// from the stored setup; the caller holds m.mu. With why set it clears: the
// old run's conversations end, the log empties and records the clear.
func (m *Manager) rebuild(ctx context.Context, operator, why string) (*Run, error) {
	if m.closed {
		return nil, apperr.New(apperr.CodeUnavailable, "the playground is shut down")
	}
	l := m.logFor(operator)
	prev := m.runs[operator]
	var saved []string
	if prev != nil {
		delete(m.runs, operator)
		var err error
		if saved, err = prev.closeSaving(why != ""); err != nil {
			m.cfg.Log.Warn("playground: stop", "operator", operator, "err", err)
		}
	}
	if why != "" {
		l.reset()
		l.add(Event{At: time.Now(), Kind: "system", Cause: "clear", Note: why, Conversations: saved,
			Delivery: []DeliveryView{}, Tasks: []TaskView{}, Problems: []string{}})
	}
	d, err := setup.Load(ctx, m.cfg.DB)
	if err != nil {
		return nil, err
	}
	tr, err := conversation.New(ctx, conversation.Config{DB: m.cfg.DB, Next: m.cfg.Items,
		Settings: conversation.Settings{Idle: forever}, Playground: true, Log: m.cfg.Log})
	if err != nil {
		return nil, err
	}
	r := &Run{operator: operator, voice: m.cfg.Voice, tracker: tr, started: time.Now(), live: map[string]bool{}, sts: map[string]string{}, st: front.Status{}, log: l}
	a, err := m.cfg.Start(ctx, d, assistant.Options{Operator: operator, Sink: brainTap{next: tr, log: l}, Brain: m.brains[operator],
		Deliver: r.delivered, Lookup: m.cfg.Lookup, SecretCheck: m.cfg.SecretCheck, KeepSession: true, Workers: m.cfg.Workers, Attachments: m.cfg.Attachments, Memory: m.cfg.Memory, Log: m.cfg.Log})
	if err != nil {
		tr.Close()
		l.add(Event{At: time.Now(), Kind: "error", Cause: "clear", Error: "the playground did not start: " + err.Error(),
			Delivery: []DeliveryView{}, Tasks: []TaskView{}, Problems: []string{}})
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
	return r, nil
}

// PromptView is a system prompt a session starts with.
type PromptView struct {
	Model     string     `json:"model"`
	Prompt    string     `json:"prompt"`
	StartedAt *time.Time `json:"started_at,omitempty" doc:"When the session with it started"`
}

// Prompts are the prompts an operator's playground uses.
type Prompts struct {
	Front PromptView `json:"front" doc:"The Front session's; before it starts, the one it will use"`
	// Next is the Front prompt the stored setup gives when it differs from
	// the session's: clearing the playground uses it.
	Next  *PromptView `json:"next,omitempty"`
	Brain *PromptView `json:"brain,omitempty" doc:"What every brain session starts with, when the brain runs"`
}

// Prompts returns the prompts an operator's playground uses.
func (m *Manager) Prompts(ctx context.Context, operator string) (Prompts, error) {
	r, err := m.Get(operator)
	if err != nil {
		return Prompts{}, err
	}
	var out Prompts
	if prompt, model, started := r.a.Front().SessionPrompt(); prompt != "" {
		out.Front = PromptView{Model: model, Prompt: prompt, StartedAt: &started}
	}
	if b := r.a.Brain(); b != nil {
		prompt, model := b.Prompt()
		out.Brain = &PromptView{Model: model, Prompt: prompt}
	}
	d, err := setup.Load(ctx, m.cfg.DB)
	if err != nil {
		return Prompts{}, err
	}
	nv, ok := storedPrompt(d, operator)
	if !ok {
		return out, nil // the operator left the setup, or it doesn't render: the session's is all there is
	}
	switch {
	case out.Front.Prompt == "":
		out.Front = nv
	case nv.Prompt != out.Front.Prompt || nv.Model != r.a.Catalog.Settings.Model: // the session's model is the one the CLI reports
		out.Next = &nv
	}
	return out, nil
}

// storedPrompt renders an operator's Front prompt from the setup d.
func storedPrompt(d setup.Data, operator string) (PromptView, bool) {
	c, p, o, err := d.For(operator)
	if err != nil {
		return PromptView{}, false
	}
	prompt, err := front.RenderPrompt(c, p, o)
	if err != nil {
		return PromptView{}, false
	}
	return PromptView{Model: c.Settings.Model, Prompt: prompt}, true
}

// brainTap passes items on, and puts the brain's in the operator's log so the
// chat shows them between the messages. The turns' envelopes and the routing
// are left out: the conversation view has them.
type brainTap struct {
	next trace.Sink
	log  *opLog
}

func (b brainTap) Emit(it trace.Item) {
	b.next.Emit(it)
	if !strings.HasPrefix(it.Type, "brain.") || it.Type == "brain.turn" || it.Type == "brain.route" {
		return
	}
	b.log.add(Event{At: it.TS, Kind: "brain", Cause: "brain", Item: &it, Delivery: []DeliveryView{}, Tasks: []TaskView{}, Problems: []string{}})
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
	_, err := r.closeSaving(false)
	return err
}

// closeSaving stops the run; with save, its operator's open conversations
// end first (the ids it returns), so a new run starts new ones.
func (r *Run) closeSaving(save bool) ([]string, error) {
	r.stop()
	err := r.a.Close()
	var ids []string
	if save {
		ids = r.tracker.EndAll(r.a.Operator.ID)
	}
	r.tracker.Close()
	return ids, err
}

func (r *Run) info() Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	in := Info{Operator: r.a.Operator.ID, Brain: r.brain, StartedAt: r.started, Status: map[string]string{}, Live: []string{}, States: map[string]string{},
		Changed: r.changed}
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
	Seq           int64             `json:"seq"`
	At            time.Time         `json:"at"`
	Kind          string            `json:"kind" enum:"turn,error,input,system,brain" doc:"input: an event, a state change or a wake, with no Front turn of its own; system: the playground was cleared or its setup changed; brain: one of the brain's items"`
	Turn          string            `json:"turn,omitempty"`
	Cause         string            `json:"cause" enum:"message,status,live,note,event,state,wake,clear,setup,brain" doc:"What started it: the page, the brain, a clear or a setup change"`
	Note          string            `json:"note,omitempty" doc:"Why the playground was cleared, or what changed"`
	Conversations []string          `json:"conversations,omitempty" doc:"The conversations a clear saved (ended)"`
	Item          *trace.Item       `json:"item,omitempty" doc:"The brain's item"`
	Message       *MessageView      `json:"message,omitempty" doc:"The operator's message, when a message started the turn"`
	Live          *LiveView         `json:"live,omitempty" doc:"The call that started or ended, when that started the turn"`
	Status        map[string]string `json:"status,omitempty" doc:"The status set, when that started the turn"`
	Input         *InputView        `json:"input,omitempty" doc:"An event, a state change or a wake the page sent"`
	Delivery      []DeliveryView    `json:"deliveries"`
	Tasks         []TaskView        `json:"tasks"`
	Problems      []string          `json:"problems"`
	Error         string            `json:"error,omitempty"`
}

// MessageView is what the operator said, so a page that comes back shows it
// again.
type MessageView struct {
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Text    string    `json:"text"`
	STTConf float64   `json:"stt_conf,omitempty"`
	// Spoken says the source takes speech: the text stands for what speech
	// to text would have heard.
	Spoken bool `json:"spoken,omitempty"`
	// Files are the files sent with it.
	Files []attachment.Attachment `json:"files,omitempty"`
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
	// Speech is set for a source with spoken output.
	Speech *SpeechView `json:"speech,omitempty"`
	// Files are the files it carries.
	Files []attachment.Attachment `json:"files,omitempty"`
}

// SpeechView is a delivery's text spoken by text to speech.
type SpeechView struct {
	Audio      string `json:"audio,omitempty" doc:"The audio's id: GET /audio/{id}"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Cached     bool   `json:"cached,omitempty" doc:"A stored voice line was reused"`
	Line       string `json:"line,omitempty" doc:"The voice line's id"`
	Error      string `json:"error,omitempty" doc:"Why there is no audio: voice is off, down, or failed"`
}

// TaskView is a task as the page shows it.
type TaskView struct {
	Thread string `json:"thread"`
	New    bool   `json:"new"`
	Text   string `json:"text"`
	// Ran tells whether the brain took it; without the brain it is only
	// shown.
	Ran bool `json:"ran"`
}

func (r *Run) event(cause string, out front.Output, err error, with func(*Event)) Event {
	ev := Event{At: time.Now(), Kind: "turn", Turn: out.Turn, Cause: cause, Delivery: []DeliveryView{}, Tasks: []TaskView{},
		Problems: append([]string{}, out.Problems...)}
	if err != nil {
		ev.Kind, ev.Error = "error", err.Error()
	}
	for _, d := range out.Deliveries {
		ev.Delivery = append(ev.Delivery, DeliveryView{Kind: d.Kind, Target: d.Target, Re: d.Re, Note: d.Note, Text: d.Text, Bubble: d.Bubble, Files: d.Files})
	}
	if with != nil {
		with(&ev)
	}
	for _, t := range out.Tasks {
		ev.Tasks = append(ev.Tasks, TaskView{Thread: t.Thread, New: t.New, Text: t.Text, Ran: r.brain})
	}
	return r.log.add(ev)
}

// delivered takes the output of the turns the brain's notes cause.
func (r *Run) delivered(out front.Output) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sp := r.speak(ctx, out)
	r.event("note", out, nil, sp)
}

// speak speaks the deliveries to sources with spoken output, as a gateway
// would, and returns what puts the audio on the event.
func (r *Run) speak(ctx context.Context, out front.Output) func(*Event) {
	views := map[int]*SpeechView{}
	for i, d := range out.Deliveries {
		src, ok := r.a.Catalog.Source(d.Target)
		if !ok || !src.Spoken() || d.Text == "" {
			continue
		}
		v := &SpeechView{}
		views[i] = v
		svc := r.voice.Get()
		if svc == nil {
			v.Error = "voice is off: set it up in the voice settings"
			continue
		}
		sp, err := svc.Speak(ctx, voice.Target{Operator: r.operator, Source: d.Target, Span: out.Turn, Sink: r.tracker}, d.Text)
		switch {
		case errors.Is(err, voice.ErrOff):
			v.Error = "voice is off: " + svc.Status().TTS.Error
		case errors.Is(err, voice.ErrNothingToSay):
			views[i] = nil
		case err != nil:
			v.Error = err.Error()
		default:
			v.Audio, v.Cached, v.Line = sp.AudioID, sp.Cached, sp.LineID
			v.DurationMS = sp.Line.Audio.Duration().Milliseconds()
		}
	}
	return func(ev *Event) {
		for i, v := range views {
			if i < len(ev.Delivery) && v != nil {
				ev.Delivery[i].Speech = v
			}
		}
	}
}

// heard records a message on a source that takes speech as what speech to
// text heard (simulated: the page sends text), in the turn's conversation.
func (r *Run) heard(m MessageView, turn string) {
	if r.tracker == nil {
		return
	}
	data := map[string]any{"text": m.Text, "simulated": true, "provider": "playground"}
	if m.STTConf > 0 {
		data["confidence"] = m.STTConf
	}
	r.tracker.Emit(trace.Item{ID: trace.NewID(m.At), TS: m.At, Trace: r.operator, Span: turn, Source: m.Source,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "voice"}, Type: "speech.heard", Data: data})
}

// --- what the page sends ---

var ids ulid.Generator

func (r *Run) handle(ctx context.Context, cause string, in front.Input, with func(*Event)) (Event, error) {
	r.turn.Lock()
	defer r.turn.Unlock()
	out, err := r.a.Handle(ctx, in)
	if err == nil {
		for _, m := range in.Msgs {
			if src, ok := r.a.Catalog.Source(m.Source); ok && src.In == front.Speech {
				r.heard(MessageView{At: m.At, Source: m.Source, Text: m.Text, STTConf: m.STTConf}, out.Turn)
			}
		}
	}
	sp := r.speak(ctx, out)
	return r.event(cause, out, err, func(ev *Event) {
		if with != nil {
			with(ev)
		}
		sp(ev)
	}), err
}

// Send is the operator saying something on a source. said is the text the
// Front gets: text, and a line naming each of the files.
func (r *Run) Send(ctx context.Context, source, text, said string, sttConf float64, files []attachment.Attachment) (Event, error) {
	src, ok := r.a.Catalog.Source(source)
	if !ok {
		return Event{}, apperr.New(apperr.CodeInvalid, "unknown source %q", source)
	}
	if len(files) > 0 && src.In == front.Speech {
		return Event{}, apperr.New(apperr.CodeInvalid, "%s is spoken: files go on a text source", source)
	}
	m := MessageView{At: time.Now(), Source: source, Text: text, STTConf: sttConf, Spoken: src.In == front.Speech, Files: files}
	return r.handle(ctx, "message", front.Input{Msgs: []front.Msg{{ID: "pg-" + ids.New().String(), At: m.At, Source: source, Text: said, STTConf: sttConf}}},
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
