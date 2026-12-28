// Package live runs the operators' live assistants (docs/gateways.md, "Live
// assistants"): one per operator, with the stored setup, fed by the gateways
// and delivering through them.
package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brainstate"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/pulsefeed"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Gateway carries deliveries out on one channel.
type Gateway interface {
	// Channel is the sources' channel it serves ("telegram").
	Channel() string
	// Deliver sends one delivery to the operator; turn is the turn's span. It
	// calls d.Arrived once the text has arrived, also when that is after it
	// returned.
	Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error
}

// Inbox is a gateway that keeps what the operator says on its channel until it
// is answered, and gives it again itself after a restart: resume leaves its
// messages alone.
type Inbox interface {
	Gateway
	KeepsInbox()
}

// Config configures a Manager.
type Config struct {
	DB *store.DB
	// Items is the item sink the conversation tracker writes to.
	Items trace.Sink
	// Flush, when set, waits until the items emitted so far are written to
	// DB: what the Front has answered is read from there.
	Flush func()
	// Probe says whether Docker can be used again, for an assistant whose
	// brain couldn't start; assistant.DockerAvailable when nil.
	Probe func(ctx context.Context) error
	// Unwritten, when set, says that items which tell what the brain already
	// has couldn't be written yet (trace.DBSink): GiveTask waits for them.
	Unwritten func() bool
	Lookup    assistant.Lookup
	// SecretCheck goes to the assistants with Lookup.
	SecretCheck assistant.SecretCheck
	// Start replaces assistant.Start (tests).
	Start func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error)
	// After and Now replace time.After and time.Now for the retries of a
	// failed start (tests).
	After func(time.Duration) <-chan time.Time
	Now   func() time.Time
	// Started is called when the assistants changed with no caller of
	// Changed to know it: a retry started one that had failed to start, or
	// a change that a call or an unreadable setup had put off took effect. It
	// must not block.
	Started func()
	// Workers gives the brain's sessions workers; nil gives them none.
	Workers brain.Workers
	// Attachments are the files operators send through the gateways.
	Attachments brain.Attachments
	// ServiceTools returns the MCP servers' tool names, for the brain's
	// advisor; nil leaves them out.
	ServiceTools func() map[string][]string
	// Memory keeps the operators' memory; nil gives the assistants none.
	Memory *memory.Service
	// Homes keeps which jobs were asked in the iOS app; nil: none was.
	Homes Homes
	Log   *slog.Logger
}

// Homes keeps the homes of the brain's jobs (docs/ios-app.md, "Answers stay in
// the app"). It is called in the turns and must not ask the Manager anything: a
// setup change that waits for the turn holds that up.
type Homes interface {
	// Home is the app's source the job was asked on; "" when it has no home.
	Home(ctx context.Context, operator, job string) (source string, err error)
	// Assign sets the homes of the tasks' jobs, before the brain gets them.
	Assign(ctx context.Context, operator string, tasks ...front.Task) error
	// Unseen are the notes of the sessions' open questions that nobody can see
	// any more. They are closed before the brain gets a turn's tasks.
	Unseen(ctx context.Context, operator string, sessions []brain.SessionView) ([]string, error)
	// Used says whether the operator ever sent a message from the app.
	Used(ctx context.Context, operator string) (bool, error)
}

// turnWait bounds how long a stop waits for the turns under way. Their
// context has ended, so only one that is delivering should take any time.
// Once it has passed, a send of the brain's news is cut too.
var turnWait = 20 * time.Second

// firstWait is how long after an operator's brain first started their news waits
// for Telegram (firstConnect).
var firstWait = 20 * time.Second

// Manager keeps every operator's live assistant.
//
// Lock order: startMu, build, mu, a run's turn, then liveMu, feedMu and lineMu.
// Only a lock later in this list may be taken while one is held, and nothing is
// taken under liveMu, feedMu or lineMu. A turn takes as long as the model
// does, so it is never waited for with mu held, which would hold up every
// operator. resuming comes before them all. Nothing but resuming is held while
// waiting in queue.
type Manager struct {
	cfg Config
	// tracker is set, under mu, by Start: until then there is nothing to
	// rebuild.
	tracker atomic.Pointer[conversation.Tracker]

	mu   sync.Mutex
	runs map[string]*run
	// failed is why an operator's assistant didn't start, by operator.
	failed map[string]string
	// configured are the operators of the setup the assistants were last
	// started from.
	configured []persona.Operator
	gateways   map[string]Gateway
	changed    bool
	closed     bool
	// underway counts the passes starting assistants and the setup changes
	// replacing them; settled is closed once there are none, and is nil then.
	underway int
	settled  chan struct{}
	// building says a pass is starting assistants, and replacing holds the
	// operators whose assistant a change under way has yet to bring back.
	building  bool
	replacing map[string]bool
	// turns counts the turns under way or waiting for one; idle, when
	// somebody waits for none to be left, is closed then.
	turns int
	idle  chan struct{}
	// firstBy is until when each operator's news waits for Telegram to connect;
	// set as their first assistant with a brain is registered, and kept by those
	// that replace it.
	firstBy map[string]time.Time
	// drainBy is when a stop gives up waiting for them: set by the first
	// Interrupt or Drain, so that a later one doesn't wait anew.
	drainBy time.Time
	// sending is the context the turns about notes deliver under, ended
	// when a stop gives up on them: closing an assistant waits for those.
	sending  context.Context
	giveUp   context.CancelFunc
	resuming sync.Mutex // one resume at a time: each reads what the last answered
	// messagesLeft, under resuming, are the operators whose messages a resume
	// didn't get through before a setup change ended it: the next one takes
	// them too.
	messagesLeft map[string]bool
	// warned is when a failing start was last logged, by operator.
	warned map[string]time.Time
	// neverStarted are the operators whose assistant has yet to start after
	// failing to: once it does, what the restart cut is answered.
	neverStarted map[string]bool
	gen          context.Context
	genStop      context.CancelFunc
	retries      sync.WaitGroup
	// resumes are the resumes' goroutines; added to under mu and not once
	// closed.
	resumes sync.WaitGroup

	// build is held while assistants are started or replaced.
	build sync.Mutex
	// setupLoaded says configured is a loaded setup's; under mu. resumed is
	// closed once the first start's resume has ended.
	setupLoaded bool
	setupRead   chan struct{} // closed once it is
	// registered says that a pass has ended with an assistant there; under mu.
	// Until then a pass takes no operator from anybody, and Configured doesn't wait for it.
	registered bool
	// probing says awaitBrain runs; under mu.
	probing     bool
	resumed     chan struct{}
	resumedOnce sync.Once
	// loaded, when a test sets it, runs once the first pass has its setup
	// and before there is a tracker.
	loaded func()
	// found, when a test sets it, runs in handle once it has the assistant
	// and before its turn.
	found func()

	// liveMu guards every run's live sources and replaced: apart from the
	// turns, so that they are read and set while one runs.
	liveMu sync.Mutex

	// line ends the queue of what is said to an operator's assistant, by
	// operator: closed once the last of it has its turn. It has a lock of its
	// own because it is left with a turn held.
	lineMu sync.Mutex
	line   map[string]chan struct{}

	// startMu makes Ensure start the assistants once; ctx is theirs, until
	// Close.
	// feeds are the running operators' Pulse feeds that publish, by
	// operator: apart from mu, since items arrive while mu is held.
	feedMu sync.Mutex
	feeds  map[string]*pulsefeed.Feed

	startMu sync.Mutex
	started bool
	ctx     context.Context
	cancel  context.CancelFunc

	// firstErr is why the first start failed before it got to the
	// assistants, and retrying says that it is being tried again; under mu.
	firstErr string
	retrying bool
	// setupErr is why the changed setup can't be loaded, and loadRetry the gen
	// a retry of that load runs under; under mu.
	setupErr  string
	loadRetry context.Context //nolint:containedctx // compared, not used
	// loading, when a test sets it, runs before a change's load.
	loading func()
}

type run struct {
	a    *assistant.Assistant
	turn sync.Mutex
	// live are the live sources (calls) going, under liveMu. replaced, under
	// liveMu too, says that a setup change took the run out of runs: a call
	// that starts or ends from then on is the new assistant's.
	live     map[string]bool
	replaced bool
	// feed reads the operator's Pulse; nil without one.
	feed     *pulsefeed.Feed
	stopFeed context.CancelFunc
	feedDone chan struct{}
	// down, under mu, is why it runs without its brain; nil when it has one,
	// or is to have none.
	down error
	// gone, under turn, says that a setup change replaced it: it is closed
	// and takes no further turn.
	gone bool
}

// close stops the feed (when it was run), then the assistant.
func (r *run) close() error {
	if r.stopFeed != nil {
		r.stopFeed()
		<-r.feedDone
	}
	return r.a.Close()
}

// New returns a Manager; Start starts the assistants.
func New(cfg Config) *Manager {
	if cfg.Start == nil {
		cfg.Start = assistant.Start
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Probe == nil {
		cfg.Probe = assistant.DockerAvailable
	}
	if cfg.Items == nil {
		cfg.Items = trace.Discard
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	m := &Manager{cfg: cfg, runs: map[string]*run{}, gateways: map[string]Gateway{}, feeds: map[string]*pulsefeed.Feed{},
		neverStarted: map[string]bool{}, firstBy: map[string]time.Time{}, resumed: make(chan struct{}), setupRead: make(chan struct{}),
		messagesLeft: map[string]bool{}, replacing: map[string]bool{}, line: map[string]chan struct{}{}}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.sending, m.giveUp = context.WithCancel(context.Background())
	m.gen, m.genStop = context.WithCancel(m.ctx)
	return m
}

// AddGateway routes deliveries on g's channel to g.
func (m *Manager) AddGateway(g Gateway) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gateways[g.Channel()] = g
}

// Ensure starts the assistants unless they run: a gateway calls it when
// it is enabled or first used. They run until Close. An operator whose
// assistant fails to start is tried again after growing delays, and at the
// next setup change. A start that fails before it gets to the operators (the
// setup doesn't load) is tried again the same way, and by the next Ensure.
func (m *Manager) Ensure() error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.ensure()
}

// ensure is Ensure; the caller holds startMu.
func (m *Manager) ensure() error {
	if m.started {
		return nil
	}
	err := m.Start(m.ctx)
	m.mu.Lock()
	// Without a tracker the first pass didn't run.
	if m.tracker.Load() == nil {
		m.firstErr = err.Error()
		if !m.retrying && !m.closed && m.ctx.Err() == nil {
			m.retrying = true
			m.retries.Add(1)
			go m.retryFirstStart()
		}
		m.mu.Unlock()
		return err
	}
	m.started = true
	recovered := m.firstErr != ""
	m.firstErr = ""
	m.mu.Unlock()
	if recovered && m.cfg.Started != nil {
		m.cfg.Started()
	}
	return err
}

// Running reports whether the assistants have been started.
func (m *Manager) Running() bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.started
}

// Start starts an assistant for every operator in the stored setup; the
// conversation tracker runs until ctx ends. A setup change made meanwhile
// takes effect before it returns.
func (m *Manager) Start(ctx context.Context) error {
	before := time.Now()
	d, failed, err := m.startFirst(ctx)
	if err != nil {
		return err
	}
	var errs []error
	var started []string
	for _, o := range d.Operators {
		if err := failed[o.ID]; err != nil {
			errs = append(errs, fmt.Errorf("live: operator %s: %w", o.ID, err))
		} else {
			started = append(started, o.ID)
		}
	}
	// A change that came before there was a tracker waits for this.
	m.rebuildIfChanged(ctx)
	if !m.goResume(func() {
		defer m.resumedOnce.Do(func() { close(m.resumed) })
		m.resume(ctx, started, before, false)
	}) {
		m.resumedOnce.Do(func() { close(m.resumed) })
	}
	return errors.Join(errs...)
}

// goResume runs a resume on a goroutine of its own, which Close waits for. It
// starts none, and says so, once the manager is closed. The caller doesn't
// hold mu.
func (m *Manager) goResume(f func()) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.resumes.Go(f)
	return true
}

// FirstResume is closed once what the assistants were answering when they last
// stopped has been given to them again.
func (m *Manager) FirstResume() <-chan struct{} { return m.resumed }

// Ready says the setup is loaded, so Configured has its operators.
func (m *Manager) Ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.setupLoaded
}

// startFirst makes the conversation tracker and runs the first pass, with the
// setup it returns.
func (m *Manager) startFirst(ctx context.Context) (setup.Data, map[string]error, error) {
	// Held from before there is a tracker: a change that sees one waits for
	// this pass, and then replaces what it started.
	m.build.Lock()
	defer m.build.Unlock()
	m.mu.Lock()
	m.changed = false // the load below has it
	m.mu.Unlock()
	d, err := setup.Load(ctx, m.cfg.DB)
	if err != nil {
		return d, nil, err
	}
	if m.loaded != nil {
		m.loaded()
	}
	tr, err := conversation.New(ctx, conversation.Config{DB: m.cfg.DB, Next: publishing{m}, Settings: d.Conversations, Log: m.cfg.Log,
		Changed: func(c conversation.Change) { m.publish(c.Operator, pulsefeed.FromConversation(c)) }})
	if err != nil {
		return d, nil, err
	}
	m.mu.Lock()
	m.tracker.Store(tr)
	m.mu.Unlock()
	go tr.Run(ctx, time.Minute)
	return d, m.buildAll(d), nil
}

// firstConnect waits while Telegram connects after the start, so that early
// news doesn't go to the web chat instead: until firstWait after the operator's
// brain has first started, and never later; also when that is an assistant put in
// the place of one that ran without its brain. It is before the turn about the news, which so
// holds up nothing else, and what ends the turn (a stop, a setup change) ends
// the wait: the news is then told by the next assistant.
func (m *Manager) firstConnect(turn context.Context, operator string) {
	for turn.Err() == nil {
		m.mu.Lock()
		c, stands := m.gateways["telegram"].(connecting)
		by, started := m.firstBy[operator] // not yet: it is about to be registered, or closed
		over := started && !m.cfg.Now().Before(by)
		m.mu.Unlock()
		if over || !stands || !c.Connecting() {
			return
		}
		select {
		case <-turn.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// SetupRead is closed once a start has read the setup: from then on Configured
// has its operators, while their assistants may still be starting.
func (m *Manager) SetupRead() <-chan struct{} { return m.setupRead }

// Starting says the operator's assistant is at its first attempt to start.
func (m *Manager) Starting(operator string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failed[operator] == starting
}

// SetupUnreadable begins the line of Problems for a changed setup that can't be
// loaded: the assistants go on with the one before it.
const SetupUnreadable = "the changed setup can't be loaded"

// BrainDown begins the line of Problems for an assistant that answers without
// its brain, as Docker is unavailable or the brain's container doesn't start.
const BrainDown = "its brain didn't start"

// Problems are what keeps the operators' assistants from working fully: an
// assistant that didn't start, and MCP servers its brain was started
// without; by operator. A first start that didn't get to the operators is
// under "".
func (m *Manager) Problems() map[string][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]string{}
	if m.firstErr != "" && m.tracker.Load() == nil {
		out[""] = []string{"the assistant didn't start: " + m.firstErr}
	}
	if m.setupErr != "" {
		out[""] = append(out[""], SetupUnreadable+": "+m.setupErr)
	}
	for id, why := range m.failed {
		out[id] = append(out[id], "the assistant didn't start: "+why)
	}
	for id, r := range m.runs {
		if err := r.down; err != nil {
			out[id] = append(out[id], BrainDown+": "+err.Error())
		}
		for _, s := range r.a.Skipped {
			out[id] = append(out[id], "its brain runs without an MCP server: "+s)
		}
	}
	return out
}

// newRun starts an operator's assistant; ctx bounds the start only.
func (m *Manager) newRun(ctx context.Context, d setup.Data, operator string, alone bool) (*run, error) {
	r := &run{live: map[string]bool{}}
	// What a turn about notes says goes out on this assistant, also when a
	// setup change has taken it from m.runs meanwhile. r.a is set by the
	// time there is something to say.
	ready := make(chan struct{})
	defer close(ready)
	deliver := func(out front.Output) {
		<-ready
		m.send(m.sending, r, out)
	}
	findNote := func(ctx context.Context, id string) (front.Note, error) {
		<-ready
		return m.replyNote(ctx, operator, r.a.Brain(), id)
	}
	noteTurn := func(ctx context.Context) (context.Context, func()) {
		<-ready
		turn, done := m.turnContext(ctx)
		if d.Telegram.Enabled && r.a.Operator.Telegram != "" {
			m.firstConnect(turn, operator)
		}
		return turn, done
	}
	var home func(context.Context, string) (string, error)
	var assign func(context.Context, ...front.Task) error
	var usesApp func(context.Context) (bool, error)
	if h := m.cfg.Homes; h != nil {
		home = func(ctx context.Context, job string) (string, error) { return h.Home(ctx, operator, job) }
		assign = func(ctx context.Context, tasks ...front.Task) error {
			// The brain may have been away when a question's rows were deleted:
			// no "yes" among these tasks may answer it. r.a is read here and not
			// through the manager, which waits during a setup change for this
			// very turn.
			if b := r.a.Brain(); b != nil {
				notes, err := h.Unseen(ctx, operator, b.Sessions())
				if err != nil {
					return err
				}
				if len(notes) > 0 {
					b.Withdraw(notes...)
				}
			}
			return h.Assign(ctx, operator, tasks...)
		}
		usesApp = func(ctx context.Context) (bool, error) { return h.Used(ctx, operator) }
	}
	a, err := m.cfg.Start(ctx, d, assistant.Options{Operator: operator, Sink: m.tracker.Load(), Brain: true, FrontAlone: alone, FindNote: findNote, Home: home, Assign: assign, UsesApp: usesApp,
		Deliver: deliver, NoteTurn: noteTurn, Lookup: m.cfg.Lookup, SecretCheck: m.cfg.SecretCheck, Workers: m.cfg.Workers,
		Attachments: m.cfg.Attachments, State: brainstate.New(m.cfg.DB, operator), Volume: "wisp-brain-" + volumeName(operator), ServiceTools: m.cfg.ServiceTools, Memory: m.cfg.Memory, Log: m.cfg.Log})
	if err != nil {
		return nil, err
	}
	r.a, r.down = a, a.BrainDown
	// Without the brain the feed stays away: what it reads is for the brain.
	if p := a.Operator.Pulse; p != nil && a.BrainDown == nil {
		lookup, log := m.cfg.Lookup, m.cfg.Log.With("operator", operator)
		connect := func(ctx context.Context) (pulsefeed.Source, error) {
			name := strings.TrimSuffix(strings.TrimPrefix(p.Creds, "${"), "}")
			creds := ""
			if lookup != nil {
				creds = lookup(name)
			}
			if creds == "" {
				return nil, fmt.Errorf("the secret %s (pulse.creds) is not set", name)
			}
			src, err := pulsefeed.Connect(pulsefeed.NATS{URL: p.URL, Creds: []byte(creds), API: p.API, Name: "wisp-" + operator, Log: log})(ctx)
			if errors.Is(err, pulsefeed.ErrCreds) {
				err = fmt.Errorf("the secret %s (pulse.creds): %w", name, err)
			}
			return src, err
		}
		r.feed = pulsefeed.New(pulsefeed.Config{Target: a, Subject: p.Subject, Publish: p.Publish, Log: log, Connect: connect})
	}
	return r, nil
}

// register makes a new run the operator's, and runs its feed; the caller
// holds mu.
func (m *Manager) register(operator string, r *run) {
	if r.feed != nil {
		m.feedMu.Lock()
		m.feeds[operator] = r.feed
		m.feedMu.Unlock()
		var fctx context.Context
		fctx, r.stopFeed = context.WithCancel(context.Background())
		r.feedDone = make(chan struct{})
		go func() { defer close(r.feedDone); r.feed.Run(fctx) }()
	}
	m.runs[operator] = r
	if _, ok := m.firstBy[operator]; !ok && r.a.BrainDown == nil {
		m.firstBy[operator] = m.cfg.Now().Add(firstWait)
	}
	if r.a.BrainDown != nil {
		m.cfg.Log.Warn("live: the brain didn't start; the assistant answers without it", "operator", operator, "err", r.a.BrainDown)
		if !m.probing && !m.closed {
			m.probing = true
			m.retries.Add(1)
			go m.awaitBrain()
		}
	}
}

// awaitBrain waits, after growing delays, for Docker to be usable again, and
// then gives the assistants that run without their brain one (restartBrainless).
// It ends once every assistant has its brain.
func (m *Manager) awaitBrain() {
	defer m.retries.Done()
	warned := m.cfg.Now() // register logs the first failure
	for delay := retryFirst; ; delay = min(2*delay, retryMax) {
		select {
		case <-m.ctx.Done():
			return
		case <-m.cfg.After(delay):
		}
		m.mu.Lock()
		missing := m.underway > 0
		for _, r := range m.runs {
			missing = missing || r.down != nil
		}
		m.probing = missing
		m.mu.Unlock()
		if !missing {
			return
		}
		err := m.cfg.Probe(m.ctx)
		if err == nil {
			err = m.restartBrainless()
		}
		if err != nil && m.cfg.Now().Sub(warned) >= warnEvery {
			warned = m.cfg.Now()
			m.cfg.Log.Warn("live: the brains still can't start", "err", err)
		}
	}
}

// restartBrainless starts a new assistant for every operator whose runs without
// its brain and isn't on a call, and puts it in the old one's place only if it
// has one: the old one answers until then. It does nothing while a setup change
// waits, which builds them all anew. It returns why brains are still missing.
func (m *Manager) restartBrainless() error {
	// No pass, change or retry starts assistants meanwhile; a change ends gen,
	// and with it the start under way.
	m.build.Lock()
	defer m.build.Unlock()
	m.mu.Lock()
	gen := m.gen
	var operators []string
	if !m.changed && !m.closed {
		for id, r := range m.runs {
			m.liveMu.Lock()
			if r.down != nil && len(r.live) == 0 {
				operators = append(operators, id)
			}
			m.liveMu.Unlock()
		}
	}
	m.mu.Unlock()
	if len(operators) == 0 {
		return nil
	}
	d, err := setup.Load(gen, m.cfg.DB)
	if err != nil {
		return err
	}
	slices.Sort(operators)
	var errs []error
	swapped := false
	for _, id := range operators {
		if gen.Err() != nil {
			break
		}
		before := time.Now()
		r, err := m.newRun(gen, d, id, false)
		if err != nil {
			errs = append(errs, fmt.Errorf("operator %s: %w", id, err))
			m.mu.Lock()
			if old := m.runs[id]; old != nil && gen.Err() == nil {
				old.down = err // what Problems says now
			}
			m.mu.Unlock()
			continue
		}
		if m.swap(gen, id, r) {
			swapped = true
			// What the brain of one that was closed instead (swap) had written and
			// nobody told.
			m.goResume(func() { m.resume(m.ctx, []string{id}, before, true) })
		}
	}
	if swapped && m.cfg.Started != nil {
		m.cfg.Started()
	}
	return errors.Join(errs...)
}

// swap puts r in the place of the operator's assistant, whose turn under way
// ends first; what is said meanwhile waits for r. It closes r instead, and says
// so, when a call has started, or a setup change or a stop has come. The caller
// holds build.
func (m *Manager) swap(gen context.Context, operator string, r *run) bool {
	m.mu.Lock()
	old := m.runs[operator]
	ok := old != nil && !m.closed && gen.Err() == nil
	if ok {
		m.liveMu.Lock()
		ok = len(old.live) == 0
		old.replaced = ok
		m.liveMu.Unlock()
	}
	if !ok {
		m.mu.Unlock()
		m.closeRun(r)
		return false
	}
	m.begin()
	m.replacing[operator] = true
	delete(m.runs, operator)
	m.mu.Unlock()
	old.turn.Lock()
	old.gone = true
	old.turn.Unlock()
	m.closeRun(old)
	m.mu.Lock()
	ok = !m.closed
	if ok {
		m.register(operator, r)
	}
	m.end()
	m.mu.Unlock()
	if !ok {
		m.closeRun(r)
	}
	return ok
}

// Operators returns the running operators, by id.
func (m *Manager) Operators() []persona.Operator {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waitPass(func() bool { return !m.building && len(m.replacing) == 0 })
	out := make([]persona.Operator, 0, len(m.runs))
	for _, r := range m.runs {
		out = append(out, r.a.Operator)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Configured returns the operators of the setup, by id, also those whose
// assistant isn't running; like Operators it waits for assistants being
// replaced. While there has been none it doesn't wait: a start can take
// minutes, also the one a setup change makes during the first.
func (m *Manager) Configured() []persona.Operator {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waitPass(func() bool { return !m.registered || !m.building && len(m.replacing) == 0 })
	by := map[string]persona.Operator{}
	for _, o := range m.configured {
		by[o.ID] = o
	}
	for id, r := range m.runs {
		by[id] = r.a.Operator // as its assistant has them
	}
	return slices.SortedFunc(maps.Values(by), func(a, b persona.Operator) int { return strings.Compare(a.ID, b.ID) })
}

// Down says whether the operator's assistant failed to start and has not been
// started since.
func (m *Manager) Down(operator string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	why, ok := m.failed[operator]
	return ok && why != starting
}

// Has says whether what an operator says now can be given to Message: they
// have a live assistant, or a setup change under way is replacing theirs, which
// Message then waits for.
func (m *Manager) Has(operator string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waitPass(func() bool { return m.runs[operator] != nil || m.replacing[operator] || !m.building })
	return !m.closed && (m.runs[operator] != nil || m.replacing[operator])
}

// get returns an operator's assistant. While one is being started for them, or
// a setup change replaces theirs, it waits, unless a stop comes.
func (m *Manager) get(operator string) (*run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waitPass(func() bool { return m.runs[operator] != nil || !m.building && !m.replacing[operator] })
	r, ok := m.runs[operator]
	if m.closed || !ok && m.ctx.Err() != nil {
		return nil, apperr.New(apperr.CodeUnavailable, "the live assistants are shut down")
	}
	if !ok {
		return nil, apperr.New(apperr.CodeNotFound, "no live assistant for operator %q", operator)
	}
	return r, nil
}

// Source returns an operator's source.
func (m *Manager) Source(operator, source string) (front.Source, bool) {
	r, err := m.get(operator)
	if err != nil {
		return front.Source{}, false
	}
	return r.a.Catalog.Source(source)
}

// TurnTimeout returns the setup's brain.turn_timeout as the operator's
// assistant has it: 0 when it sets none, or there is no assistant.
func (m *Manager) TurnTimeout(operator string) time.Duration {
	r, err := m.get(operator)
	if err != nil {
		return 0
	}
	return r.a.Data.Brain.TurnTimeout
}

// Message is the operator saying something on a source; the output's
// deliveries have gone to the gateways when it returns.
func (m *Manager) Message(ctx context.Context, operator string, msg front.Msg) (front.Output, error) {
	return m.handle(ctx, operator, front.Input{Msgs: []front.Msg{msg}})
}

// SetLive starts or ends a live source (a call).
func (m *Manager) SetLive(ctx context.Context, operator, source string, active bool) (front.Output, error) {
	if err := m.setLive(operator, source, active); err != nil {
		return front.Output{}, err
	}
	out, err := m.handle(ctx, operator, front.Input{Live: map[string]bool{source: active}})
	if !active {
		m.rebuildPutOff(ctx)
	}
	return out, err
}

// rebuildPutOff applies a setup change that was put off, if there is one, and
// says so: the caller of Changed has long returned.
func (m *Manager) rebuildPutOff(ctx context.Context) {
	if m.rebuildIfChanged(ctx) && m.cfg.Started != nil {
		m.cfg.Started()
	}
}

// setLive records that a live source started or ended, without waiting for a
// turn under way.
func (m *Manager) setLive(operator, source string, active bool) error {
	for {
		r, err := m.get(operator)
		if err != nil {
			return err
		}
		m.liveMu.Lock()
		if r.replaced {
			m.liveMu.Unlock()
			continue // get waits for the new one
		}
		if active {
			r.live[source] = true
		} else {
			delete(r.live, source)
		}
		m.liveMu.Unlock()
		return nil
	}
}

// Greeted tells the operator's Front what was already said on a live source
// as it started (a call's greeting), for its next turn.
func (m *Manager) Greeted(ctx context.Context, operator, source, text string) error {
	_, err := m.handle(ctx, operator, front.Input{Greeted: map[string]string{source: text}})
	return err
}

// Greetings are the lines the operator's persona greets a call with.
func (m *Manager) Greetings(operator string) []string {
	r, err := m.get(operator)
	if err != nil {
		return nil
	}
	return r.a.Persona.Lines.Greetings
}

// Live says whether an operator has a live source going.
func (m *Manager) Live(operator string) bool {
	r, err := m.get(operator)
	if err != nil {
		return false
	}
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	return len(r.live) > 0
}

// beginTurn counts a turn until done is called.
func (m *Manager) beginTurn() (done func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.turns++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.turns--; m.turns == 0 && m.idle != nil {
			close(m.idle)
			m.idle = nil
		}
	}
}

// Drain ends the turns under way, as Interrupt does, and waits for them, for
// turnWait at most, counted from the first call of either. A turn the Front had answered hands its tasks to the
// brain and delivers; one it hadn't leaves no answer, and its messages and
// notes are given again after the restart. A shutdown calls it while the
// gateways still deliver.
func (m *Manager) Drain() {
	m.cancel()
	m.mu.Lock()
	if m.drainBy.IsZero() {
		m.drainBy = time.Now().Add(turnWait)
	}
	timeout := time.After(time.Until(m.drainBy))
	m.mu.Unlock()
	for {
		m.mu.Lock()
		if m.turns == 0 {
			m.mu.Unlock()
			return
		}
		if m.idle == nil {
			m.idle = make(chan struct{})
		}
		idle := m.idle
		m.mu.Unlock()
		select {
		case <-idle:
		case <-timeout:
			m.cfg.Log.Warn("live: closing with a turn still under way")
			m.giveUp()
			return
		}
	}
}

func (m *Manager) handle(ctx context.Context, operator string, in front.Input) (front.Output, error) {
	// The turn ends with the manager's context; what it answered before
	// that is still delivered.
	tctx, done := m.turnContext(ctx)
	defer done()
	// In the order it was said, also when it has to wait for a setup change.
	leave := m.queue(operator)
	r, err := m.lockRun(operator)
	leave()
	if err != nil {
		return front.Output{}, &cutError{err: err}
	}
	out, err := r.a.Handle(tctx, in)
	r.turn.Unlock()
	if errors.Is(err, front.ErrNotStored) {
		return out, err // nothing goes out before the answer is written
	}
	// A stop doesn't cut the delivery of what was answered, though ctx is the
	// manager's own for a resumed message; Drain bounds the wait.
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		if len(out.Deliveries) > 0 {
			m.send(ctx, r, out) // the fallback of a failed turn
		} else if tctx.Err() != nil {
			// The Front has recorded what a stop cut, and resume gives it again.
			err = &cutError{err: err, kept: m.ctx.Err() != nil}
		}
		return out, err
	}
	m.send(ctx, r, out)
	return out, nil
}

// cutError is a turn that didn't fail by itself: a stop ended it, or there was
// no assistant to take it.
type cutError struct {
	err  error
	kept bool // by the Front, for after the restart
}

func (e *cutError) Error() string { return e.err.Error() }
func (e *cutError) Unwrap() error { return e.err }

// ErrNoBrain is GiveTask's, ShownLate's and Reported's error while the operator's
// assistant runs without its brain (BrainDown): what they were given is to be
// given again once it has one. Cut is true of it.
var ErrNoBrain error = &cutError{err: errors.New("live: the assistant runs without its brain")}

// Cut says that err, from Message, is of a turn that didn't fail by itself: a
// stop ended it, or the operator's assistant isn't there. It left no answer,
// and what it was given can be given again.
func Cut(err error) bool {
	var c *cutError
	return errors.As(err, &c)
}

// Kept says that err, from Message, is of a turn a stop cut after the Front had
// the message: it is answered after the restart, so it must not be sent again.
func Kept(err error) bool {
	var c *cutError
	return errors.As(err, &c) && c.kept
}

// turnContext counts a turn until done is called, for Drain to wait for, and
// returns a context for it that a stop ends.
func (m *Manager) turnContext(ctx context.Context) (context.Context, func()) {
	end := m.beginTurn()
	tctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	if m.ctx.Err() != nil {
		cancel() // AfterFunc does it on its own goroutine
	}
	return tctx, func() {
		stop()
		cancel()
		end()
	}
}

// queue waits until what was said to the operator's assistant before has its
// turn; leave lets the next one on.
func (m *Manager) queue(operator string) (leave func()) {
	m.lineMu.Lock()
	before, mine := m.line[operator], make(chan struct{})
	m.line[operator] = mine
	m.lineMu.Unlock()
	if before != nil {
		<-before
	}
	return func() {
		m.lineMu.Lock()
		defer m.lineMu.Unlock()
		if m.line[operator] == mine {
			delete(m.line, operator)
		}
		close(mine)
	}
}

// lockRun returns the operator's assistant with its turn locked. One that a
// setup change replaced on the way here is looked up again, once the change
// has started the new one.
func (m *Manager) lockRun(operator string) (*run, error) {
	for {
		r, err := m.get(operator)
		if err != nil {
			return nil, err
		}
		if m.found != nil {
			m.found()
		}
		r.turn.Lock()
		if !r.gone {
			return r, nil
		}
		r.turn.Unlock()
	}
}

// send sends each delivery of r's assistant through its channel's gateway, or
// the source's text companion's when that one is missing or fails. r may have
// been replaced by a setup change since it answered (see mayGet).
func (m *Manager) send(ctx context.Context, r *run, out front.Output) {
	for _, d := range out.Deliveries {
		if strings.TrimSpace(d.Text) != "" {
			d.Seen = func(source string) {
				if d.Note {
					m.seen(r, source, d.Re)
				}
				m.elsewhere(r, d, source)
			}
			if d.Note {
				d.Lost = func() { m.unshown(r, d.Re) }
			}
		}
		err := m.deliver(ctx, r, d, out.Turn)
		if err == nil {
			continue
		}
		m.problem(r, out.Turn, d, err)
		lost := func() {
			if d.Note {
				m.unshown(r, d.Re)
			}
		}
		alt := d
		if d.Home != "" { // a call that can't be made
			alt.Kind = front.KindSend
			alt = r.to(alt, d.Home)
		} else {
			src, ok := r.a.Catalog.Source(d.Target)
			if !ok || src.Companion == "" || src.Companion == d.Target {
				lost()
				continue
			}
			alt = r.to(alt, src.Companion)
			if src.Live {
				m.Emit(front.Companion(r.a.Operator.ID, out.Turn, d, alt.Target))
			}
		}
		if err := m.deliver(ctx, r, alt, out.Turn); err != nil {
			m.problem(r, out.Turn, alt, err)
			lost()
		}
	}
	for _, source := range out.Hangup {
		if err := m.hangup(ctx, r, source, out.Turn); err != nil {
			m.problem(r, out.Turn, front.Delivery{Kind: "hangup", Target: source}, err)
		}
	}
}

// elsewhere tells the Front when what it said in d arrived on another channel
// than it chose, or in writing instead of on a call: it can't know, and would
// say that it is where it sent it. Like seen it waits for no turn.
func (m *Manager) elsewhere(r *run, d front.Delivery, source string) {
	source, _, _ = strings.Cut(source, "/") // any chat of the app
	meant, ok := r.a.Catalog.Source(d.Target)
	got, known := r.a.Catalog.Source(source)
	if !ok || known && got.Channel == meant.Channel && got.Live == meant.Live {
		return
	}
	m.mu.Lock()
	if current := m.runs[r.a.Operator.ID]; current != nil {
		r = current // a setup change has replaced it
	}
	m.mu.Unlock()
	r.a.Front().Elsewhere(d.Text, d.Target, source)
}

// seen tells the brain that a note of r's arrived on source. A gateway calls it
// while it delivers, so it waits for no turn and no setup change. While one
// replaces the assistant, r's brain still saves it for the next; the one that
// has replaced it is told too. Only between r's last save and that is it lost,
// and the note counts as not seen there.
func (m *Manager) seen(r *run, source, note string) {
	for _, b := range m.brains(r) {
		b.Seen(source, note)
	}
}

// unshown tells the brain that a note of r's could not be delivered, in the
// same way as seen.
func (m *Manager) unshown(r *run, note string) {
	for _, b := range m.brains(r) {
		b.Unshown(note)
	}
}

// brains are r's brain, and that of the assistant that has replaced r.
func (m *Manager) brains(r *run) []*brain.Supervisor {
	m.mu.Lock()
	current := m.runs[r.a.Operator.ID]
	m.mu.Unlock()
	var out []*brain.Supervisor
	for _, x := range []*run{r, current} {
		if x == nil || x == r && len(out) > 0 {
			continue
		}
		if b := x.a.Brain(); b != nil {
			out = append(out, b)
		}
	}
	return out
}

// Send sends the deliveries of a turn whose Message returned
// front.ErrNotStored, once its answer is written after all. The error is Cut
// when the operator has no assistant now.
func (m *Manager) Send(ctx context.Context, operator string, out front.Output) error {
	done := m.beginTurn()
	defer done()
	r, err := m.get(operator)
	if err != nil {
		return &cutError{err: err}
	}
	m.send(context.WithoutCancel(ctx), r, out)
	return nil
}

// CallHome delivers what a call was to say, and nobody answered, to d.Home.
func (m *Manager) CallHome(ctx context.Context, operator string, d front.Delivery, turn string) error {
	r, err := m.get(operator)
	if err != nil {
		return err
	}
	d.Kind = front.KindSend
	return m.deliver(ctx, r, r.to(d, d.Home), turn)
}

// to is d for another target.
func (r *run) to(d front.Delivery, target string) front.Delivery {
	src, _ := r.a.Catalog.Source(target)
	d.Target, d.Spoken = target, src.Spoken()
	return d
}

// HangingUp is a gateway that can end a live source (a call) itself.
type HangingUp interface {
	// Hangup ends the operator's call on source once what is playing has
	// been heard.
	Hangup(ctx context.Context, op persona.Operator, source, turn string) error
}

func (m *Manager) hangup(ctx context.Context, r *run, source, turn string) error {
	src, ok := r.a.Catalog.Source(source)
	if !ok {
		return fmt.Errorf("unknown source %q", source)
	}
	m.mu.Lock()
	g := m.gateways[src.Channel]
	m.mu.Unlock()
	h, ok := g.(HangingUp)
	if !ok {
		return fmt.Errorf("the %s gateway can't hang up", src.Channel)
	}
	return h.Hangup(ctx, r.a.Operator, source, turn)
}

var (
	errNoGateway      = errors.New("no gateway runs for this channel")
	errAccountChanged = errors.New("the operator's Telegram account has changed")
)

func (m *Manager) deliver(ctx context.Context, r *run, d front.Delivery, turn string) error {
	src, ok := r.a.Catalog.Source(d.Target)
	if !ok {
		return fmt.Errorf("unknown source %q", d.Target)
	}
	m.mu.Lock()
	g := m.gateways[src.Channel]
	m.mu.Unlock()
	if err := m.mayGet(ctx, r, src.Channel); err != nil {
		// The assistants are rebuilt with the new account only later (a call
		// puts that off), and until then the gateway has the old one: a call
		// that goes on is with it, what is written goes to the web chat, and
		// no new call is made.
		if !errors.Is(err, errAccountChanged) {
			return err
		}
		if !src.Live {
			// A refused call's text comes here too, for its companion.
			f, ok := g.(*Fallback)
			if !ok {
				return err
			}
			f.redirect(r.a.Operator.ID, d, turn, d.Text, nil)
			return nil
		}
		if d.Kind == front.KindCall {
			return err
		}
	}
	if g == nil {
		return fmt.Errorf("%w (%s)", errNoGateway, src.Channel)
	}
	return g.Deliver(ctx, r.a.Operator, d, turn)
}

// mayGet says whether the operator r answered may still get it on channel, by
// the stored setup: a change made meanwhile may have removed them, or given
// them another account (errAccountChanged) while the gateway still knows the
// old one. A setup that can't be read is no reason to lose the delivery.
func (m *Manager) mayGet(ctx context.Context, r *run, channel string) error {
	res, err := config.Get(ctx, m.cfg.DB.Read(), setup.KindOperator, r.a.Operator.ID)
	if errors.Is(err, apperr.ErrNotFound) {
		return fmt.Errorf("the operator's setup: %w", err)
	}
	var o persona.Operator
	if err == nil {
		err = json.Unmarshal(res.Doc, &o)
	}
	if err != nil {
		m.cfg.Log.Warn("live: read the operator's setup; delivering", "operator", r.a.Operator.ID, "err", err)
		return nil
	}
	if channel == "telegram" && o.Telegram != r.a.Operator.Telegram {
		return errAccountChanged
	}
	return nil
}

func (m *Manager) problem(r *run, turn string, d front.Delivery, err error) {
	now := time.Now()
	m.tracker.Load().Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: r.a.Operator.ID, Span: turn, Source: d.Target,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "live"}, Type: "gateway.problem",
		Data: map[string]any{"target": d.Target, "kind": d.Kind, "error": err.Error()}})
	m.cfg.Log.Warn("live: delivery failed", "operator", r.a.Operator.ID, "target", d.Target, "err", err)
}

// Emit records an item in the live conversations (the gateways' own
// items).
func (m *Manager) Emit(it trace.Item) {
	if tr := m.tracker.Load(); tr != nil {
		tr.Emit(it)
	}
}

// Changed marks the setup changed: each assistant is rebuilt now, or when
// no call is going. It can return before that rebuild has ended: another
// caller, a call's end say, may have taken the change.
func (m *Manager) Changed(ctx context.Context) {
	m.mu.Lock()
	m.changed = true
	m.mu.Unlock()
	m.rebuildIfChanged(ctx)
}

// rebuildIfChanged replaces the assistants with those of the changed setup,
// unless there is no change or it has to wait; it says whether it did.
func (m *Manager) rebuildIfChanged(ctx context.Context) (rebuilt bool) {
	m.mu.Lock()
	if !m.changed || m.closed || m.ctx.Err() != nil || m.tracker.Load() == nil {
		m.mu.Unlock()
		return false
	}
	if m.onCall() {
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()
	// The turns under way end before the change takes effect, so that until
	// then the others are served and a resume goes on.
	m.waitTurns()
	// A setup that can't be loaded ends nothing: it is looked at before the
	// pending retries, and a pass or a resume under way, are cut.
	if _, err := setup.Load(ctx, m.cfg.DB); err != nil {
		m.mu.Lock()
		first := m.loadFailed(err)
		m.mu.Unlock()
		m.logLoadFailed(first, err)
		return false
	}
	m.mu.Lock()
	// Another change may have taken this one. A call that started meanwhile
	// leaves it, marked still, to that call's end.
	if !m.changed || m.closed || m.ctx.Err() != nil || m.onCall() {
		m.mu.Unlock()
		return false
	}
	m.changed = false
	m.genStop() // the pending retries, and an attempt under way
	// From before a pass that this ends, so that nothing takes an assistant it
	// left out for one the operator doesn't have.
	m.begin()
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.end()
	}()
	m.build.Lock()
	defer m.build.Unlock()
	// What was marked until here is in this load: a mark that another left when
	// its own load failed doesn't rebuild again.
	m.mu.Lock()
	m.changed = false
	m.mu.Unlock()
	if m.loading != nil {
		m.loading()
	}
	// Loaded while the old ones are still there: they stay if it can't be.
	d, loadErr := setup.Load(ctx, m.cfg.DB)
	// The runs are taken only now: whoever is starting assistants replaces
	// those that are there, so none is started beside one still to be closed.
	m.mu.Lock()
	m.genStop() // the retries of a pass that ran meanwhile
	if loadErr != nil {
		m.retryFailed()
		first := m.loadFailed(loadErr)
		m.mu.Unlock()
		m.logLoadFailed(first, loadErr)
		return false
	}
	m.setupErr = ""
	if m.replaceRuns() { // a call started while we waited
		m.changed = true
		m.retryFailed()
		m.mu.Unlock()
		return false
	}
	old := m.runs
	for id := range old {
		m.replacing[id] = true
	}
	m.configured = d.Operators // Configured may not wait for the pass
	m.runs, m.failed = map[string]*run{}, map[string]string{}
	m.dropFeeds()
	m.mu.Unlock()
	for _, r := range old {
		r.turn.Lock()
		r.gone = true
		r.turn.Unlock()
		m.closeRun(r)
	}
	// Past the grain of the items' times: all that the closed ones recorded
	// is from before this.
	time.Sleep(time.Millisecond)
	before := time.Now()
	for id, err := range m.buildAll(d) {
		m.cfg.Log.Warn("live: start", "operator", id, "err", err)
	}
	// Closing them cut the turns about the brain's news: it is told now.
	m.mu.Lock()
	started := slices.Sorted(maps.Keys(m.runs))
	m.mu.Unlock()
	m.goResume(func() { m.resume(m.ctx, started, before, true) })
	return true
}

// loadFailed leaves the change marked and has the load tried again; it says
// whether the setup loaded until now. The caller holds mu.
func (m *Manager) loadFailed(err error) (first bool) {
	first = m.setupErr == ""
	m.setupErr, m.changed = err.Error(), true
	// One retry for each gen. An ended one has a change under way, which makes
	// the next and loads for itself.
	if !m.closed && m.gen.Err() == nil && m.loadRetry != m.gen {
		m.loadRetry = m.gen
		m.retries.Add(1)
		go m.retryChange(m.gen)
	}
	return first
}

func (m *Manager) logLoadFailed(first bool, err error) {
	if first {
		m.cfg.Log.Warn("live: load the setup", "err", err)
	} else {
		m.cfg.Log.Debug("live: load the setup", "err", err)
	}
}

// waitTurns waits for the turn under way of each assistant, if it has one. It
// holds none of them and not mu, so another may have begun by the time it
// returns. The caller holds neither mu nor build, so a pass may add a run
// meanwhile, which isn't waited for here: what replaces the runs takes each
// one's turn before closing it.
func (m *Manager) waitTurns() {
	m.mu.Lock()
	runs := slices.Collect(maps.Values(m.runs))
	m.mu.Unlock()
	for _, r := range runs {
		r.turn.Lock()
		r.turn.Unlock() //nolint:staticcheck // the wait is the point
	}
}

// onCall says whether any operator has a live source going; the caller holds
// mu.
func (m *Manager) onCall() bool {
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	return m.busy()
}

// replaceRuns marks the runs replaced unless an operator has a live source
// going, which it reports; in one step, so that no call starts on a run that is
// about to be closed. The caller holds mu, and takes them out of runs before
// it lets go.
func (m *Manager) replaceRuns() (onCall bool) {
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	if m.busy() {
		return true
	}
	for _, r := range m.runs {
		r.replaced = true
	}
	return false
}

// busy is onCall for a caller that holds liveMu too.
func (m *Manager) busy() bool {
	for _, r := range m.runs {
		if len(r.live) > 0 {
			return true
		}
	}
	return false
}

// Interrupt ends the starting of assistants, a pending retry and an attempt
// under way, so that a shutdown doesn't wait for Docker, and the turns under
// way, so that it doesn't wait for a model. The assistants that run keep
// running until Close. It starts Drain's limit: a setup change under way
// waits for what is being sent, and Drain may only be called after it.
func (m *Manager) Interrupt() {
	m.cancel()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.drainBy.IsZero() {
		m.drainBy = time.Now().Add(turnWait)
		time.AfterFunc(turnWait, m.giveUp)
	}
}

// Close stops every assistant, after the turns under way (see Drain).
func (m *Manager) Close() error {
	m.Drain()
	m.mu.Lock()
	m.closed = true
	runs := m.runs
	m.runs = map[string]*run{}
	m.mu.Unlock()
	defer m.giveUp()
	m.retries.Wait()
	// A pass under way closes what it started too late, before this returns.
	m.build.Lock()
	m.build.Unlock() //nolint:staticcheck // the wait is the point
	m.dropFeeds()
	// At once: with a Docker that hangs, each removal takes its whole limit, and
	// one after another they outlast the time a stop has.
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var errs []error
	for _, r := range runs {
		wg.Go(func() {
			err := r.close()
			errMu.Lock()
			defer errMu.Unlock()
			errs = append(errs, err)
		})
	}
	wg.Wait()
	m.waitResumes()
	if tr := m.tracker.Load(); tr != nil {
		tr.Close()
	}
	return errors.Join(errs...)
}

// waitResumes waits for the resumes, which the manager's context has ended, for
// no longer than what is left of Drain's limit.
func (m *Manager) waitResumes() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.resumes.Wait()
	}()
	m.mu.Lock()
	left := time.Until(m.drainBy)
	m.mu.Unlock()
	select {
	case <-done:
		return
	case <-time.After(left):
	}
	select {
	case <-done: // the limit was over before this looked
	default:
		m.cfg.Log.Warn("live: closing with a resume still under way")
	}
}

// Brain is a live assistant's brain as the console shows it.
type Brain struct {
	Operator string `json:"operator"`
	// Running is false when the assistant runs without a brain (no image).
	Running  bool                `json:"running"`
	Model    string              `json:"model,omitempty"`
	Sessions []brain.SessionView `json:"sessions"`
	// Routines are the brain's routines, with a cron one's next run.
	Routines []brain.RoutineView `json:"routines"`
	// Pulse is what the operator's Pulse feed has read; nil without one.
	Pulse *pulsefeed.Status `json:"pulse,omitempty"`
	// World is the states and events the assistant knows, and the status
	// they give.
	World assistant.World `json:"world"`
}

// Brains returns each live assistant's brain, by operator.
func (m *Manager) Brains() []Brain {
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	out := make([]Brain, 0, len(runs))
	for _, r := range runs {
		b := Brain{Operator: r.a.Operator.ID, Sessions: []brain.SessionView{}, Routines: []brain.RoutineView{}, World: r.a.World()}
		if s := r.a.Brain(); s != nil {
			b.Running = true
			_, b.Model = s.Prompt()
			b.Sessions = s.Sessions()
			b.Routines = s.Routines()
		}
		if r.feed != nil {
			st := r.feed.Status()
			b.Pulse = &st
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Operator < out[j].Operator })
	return out
}

// Wake sends an outside system's message to an operator's brain: to a
// session's thread, or with no thread to whichever routine takes it.
func (m *Manager) Wake(operator, thread, text string) error {
	r, err := m.get(operator)
	if err != nil {
		return err
	}
	b := r.a.Brain()
	if b == nil {
		return apperr.New(apperr.CodeUnavailable, "operator %q's assistant runs without a brain", operator)
	}
	return b.Wake(brain.Wake{Thread: thread, Text: text, Origin: brain.OriginAPI})
}

// volumeName makes an operator id safe in a Docker volume name: letters,
// digits, '_', '.' and '-' are kept, anything else becomes '_'.
func volumeName(operator string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-", c) {
			return c
		}
		return '_'
	}, operator)
}

// publishing passes items on to the item sink and publishes them to their
// operator's Pulse.
type publishing struct{ m *Manager }

func (p publishing) Emit(it trace.Item) {
	p.m.cfg.Items.Emit(it)
	if o, ok := pulsefeed.FromItem(it); ok {
		p.m.publish(it.Trace, o)
	}
}

func (p publishing) EmitAll(items []trace.Item) (stored func(context.Context) error) {
	stored = trace.EmitAll(p.m.cfg.Items, items)
	for _, it := range items {
		if o, ok := pulsefeed.FromItem(it); ok {
			p.m.publish(it.Trace, o)
		}
	}
	return stored
}

// publish queues an event on the operator's feed, when it publishes.
func (m *Manager) publish(operator string, o pulsefeed.Out) {
	m.feedMu.Lock()
	f := m.feeds[operator]
	m.feedMu.Unlock()
	if f != nil {
		f.Publish(o)
	}
}

// dropFeeds forgets the feeds of runs being stopped.
func (m *Manager) dropFeeds() {
	m.feedMu.Lock()
	m.feeds = map[string]*pulsefeed.Feed{}
	m.feedMu.Unlock()
}
