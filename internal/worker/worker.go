// Package worker runs the brain's workers (docs/brain.md, "Workers"):
// interactive Claude Code in herdr-core terminals, one per job, each in its
// own working directory with its own settings. Every worker's terminal is
// recorded whole, from start to exit (go-x term/recording), for live
// viewers and replay. Its state, its turns and its permission requests are
// reported to whoever listens for its operator: the brain supervisor,
// which wakes the session that started it.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/claude/hooks"
	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/term/recording"
	"github.com/aurimasniekis/go-x/ulid"
)

// Defaults.
const (
	DefaultCols              = 120
	DefaultRows              = 40
	DefaultPermissionTimeout = 10 * time.Minute
	// DefaultPermissionLimit is Config.PermissionLimit's.
	DefaultPermissionLimit   = time.Hour
	DefaultMaxRecordingBytes = 256 << 20
	DefaultStopGrace         = 10 * time.Second
	// DefaultMaxWorkers is wisp serve's --max-workers.
	DefaultMaxWorkers = 4
)

// Phases of a worker, as claude/interactive classifies them.
const (
	PhaseStarting   = string(interactive.PhaseStarting)
	PhaseIdle       = string(interactive.PhaseIdle)
	PhaseWorking    = string(interactive.PhaseWorking)
	PhaseBackground = string(interactive.PhaseBackground)
	PhaseDone       = string(interactive.PhaseDone)
	PhaseBlocked    = string(interactive.PhaseBlocked)
	PhaseError      = string(interactive.PhaseError)
	PhaseFinished   = string(interactive.PhaseFinished)
)

// Event kinds.
const (
	EventStarted    = "started"
	EventTurn       = "turn"       // a turn ended: the worker waits for the next message
	EventBlocked    = "blocked"    // it waits on a dialog (a question or a login)
	EventPermission = "permission" // it asks to use a tool
	EventDecided    = "decided"    // a permission was answered
	EventFinished   = "finished"   // the program ended
	EventTakeover   = "takeover"   // a person took the terminal over
	EventHandback   = "handback"   // they handed it back
	// EventWorking is the worker working again, after any other phase. Nobody
	// is woken by it: it only says that what was waited on is over.
	EventWorking = "working"
)

// Errors.
var (
	ErrNotFound = errors.New("worker: no such worker")
	ErrFinished = errors.New("worker: the worker has finished")
	ErrNoPerm   = errors.New("worker: no such permission request")
	// ErrTakenOver refuses what would type into a terminal a person has
	// taken over, or a second takeover.
	ErrTakenOver = errors.New("worker: a person has taken the terminal over")
	// ErrNotTaken refuses input or a handback without a takeover by the
	// same person.
	ErrNotTaken = errors.New("worker: the terminal is not taken over by you")
)

// FullError refuses a worker when Config.MaxWorkers run.
type FullError struct {
	// Running counts the workers that hold memory, over all operators: every
	// one not ended, idle and blocked ones and those starting included.
	Running, Max int
}

func (e *FullError) Error() string {
	return fmt.Sprintf("worker: %d workers run already, and the limit is %d", e.Running, e.Max)
}

// Spec starts a worker.
type Spec struct {
	Operator string
	// Thread is the brain session that owns the worker.
	Thread string
	// Goal is the first message.
	Goal string
	// Files are copied into the directory's attachments/ folder.
	Files []File
	// Busy, when set, reports whether a permission request of one of the
	// session's workers is to wait: the session has a turn that runs or waits
	// to run, or another question open. The request's time stands still
	// meanwhile, as the session may have to ask the operator, or hold their
	// answer. It is called without the manager's lock.
	Busy func(worker, permission string) bool
}

// File is a file to give a worker: Path's contents as attachments/Name.
type File struct {
	Name string
	Path string
}

// Permission is a tool call waiting for a decision.
type Permission struct {
	ID      string          `json:"id"`
	Tool    string          `json:"tool"`
	Summary string          `json:"summary"`
	Input   json.RawMessage `json:"input,omitempty"`
	Asked   time.Time       `json:"asked"`
}

// Info describes a worker.
type Info struct {
	ID       string `json:"id"`
	Operator string `json:"operator"`
	Thread   string `json:"thread"`
	Goal     string `json:"goal"`
	Dir      string `json:"dir"`
	// Session is the Claude Code session id.
	Session string     `json:"session,omitempty"`
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
	Phase   string     `json:"phase"`
	// Blocked is what a blocked worker waits on: permission, question or
	// auth.
	Blocked  string `json:"blocked,omitempty"`
	Turn     uint64 `json:"turn"`
	Title    string `json:"title,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	// Reason is how it ended: exited, killed, stopped, lost.
	Reason  string       `json:"reason,omitempty"`
	Pending []Permission `json:"pending,omitempty"`
	// Rules are the permission rules granted for the rest of the job.
	Rules []string `json:"rules,omitempty"`
	// TakenBy is who has taken the terminal over; the brain does not type
	// into it meanwhile.
	TakenBy string `json:"taken_by,omitempty"`
}

// Live reports whether the worker still runs.
func (i Info) Live() bool { return i.Ended == nil }

// Event is something a worker did.
type Event struct {
	Kind       string
	Worker     Info
	Permission *Permission
	// Allowed is the decision, for EventDecided.
	Allowed bool
	// Why says why a request was denied without anyone deciding it, for
	// EventDecided; Cut says that the hook which asked went away, so the
	// worker may still be at its dialog.
	Why string
	Cut bool
	// Report is what the worker reported, for EventReport.
	Report *Report
}

// Config configures a Manager.
type Config struct {
	// Dir is the data directory: herdr/ (the core), work/ (the working
	// directories), workers/ (each worker's settings and description) and
	// recordings/ are under it.
	Dir string
	// Hook is the binary (and fixed arguments) Claude Code runs for hooks;
	// the hooks package appends the word "hook", so [/usr/local/bin/wisp]
	// runs `wisp hook`.
	Hook []string
	// Claude is the Claude Code binary; "claude" when empty.
	Claude string
	// Auth returns the credential workers run with; none when nil.
	Auth func() (settings.Auth, error)
	// Model is the workers' model; Claude Code's default when empty.
	Model string
	// Allow are permission rules every worker gets, such as
	// "Bash(go test:*)"; everything else outside its directory asks.
	Allow []string
	// Rules, when set, gives more rules on each start (the brain settings'
	// workers section), so a change applies to the next worker.
	Rules func(ctx context.Context) (Rules, error)
	// MaxWorkers is how many workers may run at once, over all operators;
	// Start then refuses with a FullError. Zero means no limit.
	MaxWorkers int
	// PermissionTimeout is how long a permission request waits for an
	// answer before it is denied, from when its session was last busy
	// (Spec.Busy); DefaultPermissionTimeout when zero.
	PermissionTimeout time.Duration
	// PermissionLimit is how long a request waits at most, busy or not;
	// DefaultPermissionLimit when zero, never less than PermissionTimeout.
	PermissionLimit time.Duration
	// MaxRecordingBytes caps one recording; DefaultMaxRecordingBytes when
	// zero.
	MaxRecordingBytes int64
	// StopGrace is how long a stopped worker gets after the interrupt
	// before it is killed; DefaultStopGrace when zero.
	StopGrace time.Duration
	// Core is the herdr-core client (tests); when nil, Open starts an
	// isolated core under Dir/herdr and stops it on Close.
	Core *core.Client
	// SecretsDir is where launch secrets are staged for the shim; a
	// private directory next to the sockets when empty.
	SecretsDir string
	Log        *slog.Logger
	Now        func() time.Time
}

// Manager runs workers. It is safe for concurrent use.
type Manager struct {
	cfg   Config
	core  *core.Client
	cl    *interactive.Client
	hooks *hooks.Server
	hub   recording.Hub
	stop  func()

	mu        sync.Mutex
	workers   map[string]*job
	preparing int // workers being started that are not in workers yet
	listeners map[string]map[int]func(Event)
	nextL     int
	closed    bool

	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup // watchers and recorders
	hooksDone chan struct{}
	// run is the directory of sockets and staged secrets.
	run string
}

type job struct {
	info    Info
	sess    *interactive.Session
	cancel  context.CancelFunc
	busy    func(worker, permission string) bool // Spec.Busy
	pending map[string]*request
	seq     int
	// stopping is set by Stop, so the end is reported as stopped.
	stopping bool
	// rec is the recording's writer while it records.
	rec *recording.Writer
	// recording says that the recording is still written, or about to be, and
	// full that it reached MaxRecordingBytes.
	recording, full bool
	// take is a person's attachment while they have the terminal, and
	// takeIdle hands it back after TakeoverIdle without input.
	take     *core.Stream
	takeIdle *time.Timer
}

type request struct {
	Permission
	in hooks.HookInput
	ch chan decision
}

type decision struct {
	allow, always bool
	why           string
	// unanswered says the request was denied without anyone deciding it, and
	// cut that the hook which asked went away.
	unanswered, cut bool
}

var ids ulid.Generator

// labelWorker labels a worker's terminal in the core with its id.
const labelWorker = "wisp.worker"

// Open starts the manager: the herdr core (unless Config.Core is set) and
// the hooks socket. Workers a previous run left unfinished are marked lost,
// and those still running are ended.
func Open(ctx context.Context, cfg Config) (*Manager, error) {
	if !filepath.IsAbs(cfg.Dir) {
		return nil, fmt.Errorf("worker: dir %q is not absolute", cfg.Dir)
	}
	if cfg.Claude == "" {
		cfg.Claude = "claude"
	}
	if cfg.PermissionTimeout <= 0 {
		cfg.PermissionTimeout = DefaultPermissionTimeout
	}
	if cfg.PermissionLimit <= 0 {
		cfg.PermissionLimit = DefaultPermissionLimit
	}
	cfg.PermissionLimit = max(cfg.PermissionLimit, cfg.PermissionTimeout)
	if cfg.MaxRecordingBytes <= 0 {
		cfg.MaxRecordingBytes = DefaultMaxRecordingBytes
	}
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = DefaultStopGrace
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	for _, d := range []string{"work", "workers", "recordings"} {
		if err := os.MkdirAll(filepath.Join(cfg.Dir, d), 0o700); err != nil {
			return nil, fmt.Errorf("worker: %w", err)
		}
	}
	run, err := runDir(cfg.Dir)
	if err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg, workers: map[string]*job{}, listeners: map[string]map[int]func(Event){}, run: run}
	m.ctx, m.cancel = context.WithCancel(context.WithoutCancel(ctx))
	if err := m.load(); err != nil {
		return nil, err
	}
	m.core = cfg.Core
	if m.core == nil {
		c, stop, err := startCore(ctx, cfg.Dir, run)
		if err != nil {
			return nil, err
		}
		m.core, m.stop = c, stop
	}
	if err := m.endLeft(ctx); err != nil {
		m.Close()
		return nil, err
	}
	if cfg.SecretsDir == "" {
		cfg.SecretsDir = run
	}
	opts := []interactive.Option{interactive.WithBinary(cfg.Claude), interactive.WithLogger(cfg.Log),
		interactive.WithSecretsDir(cfg.SecretsDir)}
	m.cl = interactive.New(m.core, opts...)
	if err := m.cl.SweepSecrets(ctx, 10*time.Minute); err != nil {
		cfg.Log.Warn("worker: sweep launch secrets", "err", err)
	}
	if err := m.serveHooks(); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

// load reads the workers a previous run left; unfinished ones are lost.
func (m *Manager) load() error {
	dir := filepath.Join(m.cfg.Dir, "workers")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "worker.json")) //nolint:gosec // our own data directory
		if err != nil {
			continue
		}
		var in Info
		if json.Unmarshal(b, &in) != nil || in.ID != e.Name() {
			continue
		}
		in.TakenBy = "" // no takeover outlives the process
		if in.Ended == nil {
			now := m.cfg.Now().UTC()
			in.Ended, in.Reason, in.Phase, in.Pending = &now, "lost", PhaseFinished, nil
			m.save(in)
		}
		m.workers[in.ID] = &job{info: in, pending: map[string]*request{}}
	}
	return nil
}

// leftTimeout bounds how long ending the workers of a crashed wisp may take.
const leftTimeout = 30 * time.Second

// endLeft ends the workers that a wisp that crashed left running in the core.
// Nothing hears from them any more, and they would run beside the ones
// Config.MaxWorkers counts.
func (m *Manager) endLeft(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, leftTimeout)
	defer cancel()
	for {
		ls, err := m.core.List(ctx, core.ListRequest{})
		if err != nil {
			return fmt.Errorf("worker: workers left running: %w", err)
		}
		var wg sync.WaitGroup
		left := 0
		for _, t := range ls.Terminals {
			id, ours := t.Labels[labelWorker]
			if !ours || !t.Live() {
				continue
			}
			left++
			wg.Go(func() {
				_, err := m.core.Kill(ctx, t.Address)
				m.cfg.Log.Warn("worker: ended a worker that a crash left running", "worker", id, "err", err)
			})
		}
		if left == 0 {
			return nil
		}
		wg.Wait()
		select { // then look again: only the core's list says that they ended
		case <-ctx.Done():
			return fmt.Errorf("worker: %d workers left running did not end: %w", left, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (m *Manager) save(in Info) {
	b, err := json.MarshalIndent(in, "", "  ")
	if err == nil {
		dir := filepath.Join(m.cfg.Dir, "workers", in.ID)
		if err = os.MkdirAll(dir, 0o700); err == nil {
			err = os.WriteFile(filepath.Join(dir, "worker.json"), b, 0o600)
		}
	}
	if err != nil {
		m.cfg.Log.Warn("worker: save", "worker", in.ID, "err", err)
	}
}

// Close stops every live worker, the core it started and the hooks socket.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	var live []*interactive.Session
	for _, j := range m.workers {
		if j.sess != nil && j.info.Live() {
			live = append(live, j.sess)
		}
	}
	m.mu.Unlock()
	grace := min(m.cfg.StopGrace, 3*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*grace+5*time.Second)
	var wg sync.WaitGroup
	for _, s := range live {
		wg.Go(func() { _, _ = s.Stop(ctx, grace) })
	}
	wg.Wait()
	cancel()
	// Give the watchers a moment to record how they ended.
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	m.cancel()
	m.wg.Wait()
	if m.hooksDone != nil {
		<-m.hooksDone
	}
	if m.stop != nil {
		m.stop()
	}
	// A run directory outside Dir is a temporary one.
	if rel, err := filepath.Rel(m.cfg.Dir, m.run); err != nil || strings.HasPrefix(rel, "..") {
		_ = os.RemoveAll(m.run)
	} else {
		_ = os.Remove(filepath.Join(m.run, "hooks.sock"))
	}
}

// Forget deletes the finished workers of these threads: their record,
// recording, settings and working directory. Live workers stay. It
// returns how many it deleted.
func (m *Manager) Forget(threads []string) (int, error) {
	if len(threads) == 0 {
		return 0, nil
	}
	m.mu.Lock()
	var gone []Info
	for id, j := range m.workers {
		if j.info.Ended != nil && slices.Contains(threads, j.info.Thread) {
			gone = append(gone, j.info)
			delete(m.workers, id)
		}
	}
	m.mu.Unlock()
	var errs []error
	for _, in := range gone {
		for _, dir := range []string{filepath.Join(m.cfg.Dir, "workers", in.ID), m.RecordingDir(in.ID), in.Dir} {
			if dir == "" || !strings.HasPrefix(dir, m.cfg.Dir+string(filepath.Separator)) {
				continue // only what is ours
			}
			if err := os.RemoveAll(dir); err != nil {
				errs = append(errs, err)
			}
		}
		if in.Dir != "" {
			_ = os.Remove(filepath.Dir(in.Dir)) // the thread's directory, once empty
		}
	}
	return len(gone), errors.Join(errs...)
}

// Hub fans out the recordings' records to live viewers, by worker id.
func (m *Manager) Hub() *recording.Hub { return &m.hub }

// RecordingDir is where a worker's recording is.
func (m *Manager) RecordingDir(id string) string {
	return filepath.Join(m.cfg.Dir, "recordings", id)
}

// Recording says whether the worker's recording is still written, or about to
// be. It is false for a worker that isn't known.
func (m *Manager) Recording(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.workers[id]
	return j != nil && j.recording
}

// Full says whether a recording that is being written has reached its limit:
// nothing more is stored, or given to the Hub, although the worker may go on.
// A recording that is no longer written says it with a trunc record.
func (m *Manager) Full(id string) bool {
	m.mu.Lock()
	j := m.workers[id]
	if j == nil || j.full || j.rec == nil {
		full := j != nil && j.full
		m.mu.Unlock()
		return full
	}
	w := j.rec
	m.mu.Unlock()
	// The writer says it once.
	_, full := w.Truncation()
	if full {
		m.mu.Lock()
		j.full = true
		m.mu.Unlock()
	}
	return full
}

// Flush writes what the worker's recording buffers, so a reader of the
// stored recording sees every record published so far.
func (m *Manager) Flush(id string) {
	m.mu.Lock()
	var w *recording.Writer
	if j := m.workers[id]; j != nil {
		w = j.rec
	}
	m.mu.Unlock()
	if w != nil {
		_ = w.Flush()
	}
}

// Listen calls fn with every event of the operator's workers until stop.
// fn must not block for long.
func (m *Manager) Listen(operator string, fn func(Event)) (stop func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextL++
	n := m.nextL
	if m.listeners[operator] == nil {
		m.listeners[operator] = map[int]func(Event){}
	}
	m.listeners[operator][n] = fn
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.listeners[operator], n)
	}
}

// emit tells the operator's listeners. m.mu is not held.
func (m *Manager) emit(ev Event) {
	m.mu.Lock()
	fns := slices.Collect(maps.Values(m.listeners[ev.Worker.Operator]))
	m.mu.Unlock()
	for _, fn := range fns {
		fn(ev)
	}
}

// List returns the workers, newest first; operator "" lists everyone's.
func (m *Manager) List(operator string) []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Info{}
	for _, j := range m.workers {
		if operator == "" || j.info.Operator == operator {
			out = append(out, j.snapshot())
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID > out[b].ID })
	return out
}

// Get returns a worker.
func (m *Manager) Get(id string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.workers[id]
	if !ok {
		return Info{}, ErrNotFound
	}
	return j.snapshot(), nil
}

// snapshot copies the info with its pending requests. m.mu is held.
func (j *job) snapshot() Info {
	in := j.info
	in.Rules = slices.Clone(in.Rules)
	in.Pending = nil
	for _, r := range j.pending {
		in.Pending = append(in.Pending, r.Permission)
	}
	sort.Slice(in.Pending, func(a, b int) bool { return in.Pending[a].Asked.Before(in.Pending[b].Asked) })
	return in
}

func (m *Manager) live(id string) (*job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.workers[id]
	if !ok {
		return nil, ErrNotFound
	}
	if !j.info.Live() || j.sess == nil {
		return nil, ErrFinished
	}
	return j, nil
}

// reserve counts one more worker as being started, or refuses it: shut
// down, or Config.MaxWorkers run.
func (m *Manager) reserve() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("worker: shut down")
	}
	n := m.preparing
	for _, j := range m.workers {
		if j.info.Live() {
			n++
		}
	}
	if m.cfg.MaxWorkers > 0 && n >= m.cfg.MaxWorkers {
		return &FullError{Running: n, Max: m.cfg.MaxWorkers}
	}
	m.preparing++
	return nil
}

// Start starts a worker on a goal. At Config.MaxWorkers it refuses with a
// FullError.
func (m *Manager) Start(ctx context.Context, spec Spec) (Info, error) {
	if strings.TrimSpace(spec.Goal) == "" {
		return Info{}, errors.New("worker: a worker needs a goal")
	}
	if spec.Thread == "" || spec.Operator == "" {
		return Info{}, errors.New("worker: a worker needs an operator and a thread")
	}
	if err := m.reserve(); err != nil {
		return Info{}, err
	}
	reserved := true
	defer func() {
		if reserved {
			m.mu.Lock()
			m.preparing--
			m.mu.Unlock()
		}
	}()
	now := m.cfg.Now().UTC()
	id := "w-" + strings.ToLower(ids.NewAt(now).String())
	dir := filepath.Join(m.cfg.Dir, "work", safe(spec.Thread), id)
	rs, err := m.rules(ctx)
	if err != nil {
		return Info{}, err
	}
	// Every worker starts in a fresh empty directory: it clones or fetches
	// what its job needs there.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Info{}, fmt.Errorf("worker: %w", err)
	}
	if err := giveFiles(dir, spec.Files); err != nil {
		_ = os.RemoveAll(dir)
		return Info{}, err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return Info{}, fmt.Errorf("worker: %w", err)
	}
	launch, rules, err := m.launch(id, real, rs.Allow, rs.MCP, rs.Model, ToolkitName)
	if err != nil {
		m.hooks.Unregister(id)
		return Info{}, err
	}
	in := Info{ID: id, Operator: spec.Operator, Thread: spec.Thread, Goal: spec.Goal, Dir: real, Started: now,
		Phase: PhaseStarting, Rules: rules}
	jctx, cancel := context.WithCancel(m.ctx)
	j := &job{info: in, cancel: cancel, busy: spec.Busy, pending: map[string]*request{}}
	m.mu.Lock()
	m.workers[id] = j // counts from here on
	m.preparing--
	reserved = false
	m.mu.Unlock()
	sess, err := m.cl.Start(ctx, interactive.Spec{Name: id, Cwd: real, Launch: launch, Prompt: spec.Goal, NoParent: true,
		Size:   &core.Size{Cols: DefaultCols, Rows: DefaultRows},
		Labels: map[string]string{labelWorker: id, "wisp.operator": spec.Operator, "wisp.thread": spec.Thread}})
	if err != nil {
		cancel()
		m.hooks.Unregister(id)
		m.mu.Lock()
		delete(m.workers, id)
		m.mu.Unlock()
		return Info{}, fmt.Errorf("worker: start: %w", err)
	}
	m.mu.Lock()
	j.sess, j.info.Session = sess, sess.ID()
	j.recording = true
	snap := j.snapshot()
	m.mu.Unlock()
	m.save(snap)
	m.wg.Add(2)
	go m.record(jctx, id, sess)
	go m.watch(jctx, id, sess)
	m.emit(Event{Kind: EventStarted, Worker: snap})
	return snap, nil
}

// Rules are the permission rules every worker gets.
type Rules struct {
	Allow []string
	// MCP gives workers MCP servers (tools.Set.Profile): their
	// configuration, deny rules and secrets. Their tools are allowed.
	MCP settings.Profile
	// Model, when set, replaces Config.Model.
	Model string
}

// rules is the configured rules with those of Config.Rules added.
func (m *Manager) rules(ctx context.Context) (Rules, error) {
	rs := Rules{Allow: slices.Clone(m.cfg.Allow), Model: m.cfg.Model}
	if m.cfg.Rules == nil {
		return rs, nil
	}
	more, err := m.cfg.Rules(ctx)
	if err != nil {
		return Rules{}, fmt.Errorf("worker: rules: %w", err)
	}
	for _, r := range more.Allow {
		if !slices.Contains(rs.Allow, r) {
			rs.Allow = append(rs.Allow, r)
		}
	}
	rs.MCP = more.MCP
	if more.Model != "" {
		rs.Model = more.Model
	}
	return rs, nil
}

// launch renders the worker's settings: its directory trusted, edits in
// it accepted, the configured rules allowed, everything else asked through
// the PermissionRequest hook; AskUserQuestion and plan mode are denied, so
// a question ends the turn in plain text.
func (m *Manager) launch(id, dir string, allowRules []string, servers settings.Profile, model, toolkit string) (settings.Launch, []string, error) {
	reg, err := m.hooks.Register(id)
	if err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: hooks: %w", err)
	}
	hookEnv, err := reg.Env()
	if err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: hooks: %w", err)
	}
	hs, _, err := reg.Settings(m.cfg.Hook[0], m.cfg.Hook[1:]...)
	if err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: hooks: %w", err)
	}
	cfgDir := filepath.Join(m.cfg.Dir, "workers", id, "config")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: %w", err)
	}
	if cfgDir, err = filepath.EvalSymlinks(cfgDir); err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: %w", err)
	}
	layout := settings.Layout{ConfigDir: cfgDir, WorkDir: dir}
	protect, err := settings.ProtectRules(layout)
	if err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: %w", err)
	}
	p := settings.Unattended([]string{dir}, settings.DenyTerminalPrompts())
	s := p.Session
	s.Permissions.DenyInsteadOfPrompting = new(false) // the hook asks instead
	// Auto mode: a classifier allows what fits the goal; only what it
	// can't settle reaches the operator through the hook.
	s.Permissions.DefaultMode = settings.ModeAuto
	p.User.Settings = &settings.Settings{SkipAutoPermissionPrompt: new(true)}
	// The folders above the worker's are the server's, not the job's: their
	// CLAUDE.md files (and their imports, which wait at a dialog) are left out.
	excludes, err := json.Marshal(ancestorMemory(dir))
	if err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: %w", err)
	}
	if s.Extra == nil {
		s.Extra = map[string]json.RawMessage{}
	}
	s.Extra["claudeMdExcludes"] = excludes
	allow := []string{}
	for _, r := range allowRules {
		s.Permissions.Allow = append(s.Permissions.Allow, settings.PermissionRule(r))
		allow = append(allow, r)
	}
	s.Permissions.Deny = append(s.Permissions.Deny, protect...)
	// The MCP servers for workers: only these (strict), their tools allowed
	// but their deny lists, their secrets staged like the hook's.
	p.MCP, p.StrictMCP = servers.MCP, true
	if toolkit != "" {
		// Its toolkit: how it reports, with the guide that says so. The
		// name is wisp's: an operator's server of that name gives way.
		p.MCP.Servers = maps.Clone(p.MCP.Servers)
		if p.MCP.Servers == nil {
			p.MCP.Servers = map[string]settings.MCPServer{}
		}
		p.MCP.Servers[toolkit] = m.toolkitServer(toolkit)
		p.User.ClaudeMD = guide(toolkit)
		s.Permissions.Allow = append(s.Permissions.Allow, settings.PermissionRule("mcp__"+toolkit))
	}
	for _, name := range slices.Sorted(maps.Keys(servers.MCP.Servers)) {
		s.Permissions.Allow = append(s.Permissions.Allow, settings.PermissionRule("mcp__"+name))
		allow = append(allow, "mcp__"+name)
	}
	if servers.Session != nil && servers.Session.Permissions != nil {
		s.Permissions.Deny = append(s.Permissions.Deny, servers.Session.Permissions.Deny...)
	}
	s.Hooks = hs.Hooks
	if model != "" {
		s.Model = model
	}
	p.SecretEnv = settings.Secrets(hookEnv)
	for k, v := range servers.SecretEnv {
		if _, taken := p.SecretEnv[k]; !taken {
			p.SecretEnv[k] = v
		}
	}
	if m.cfg.Auth != nil {
		if p.Auth, err = m.cfg.Auth(); err != nil {
			return settings.Launch{}, nil, fmt.Errorf("worker: credential: %w", err)
		}
	}
	b, err := p.Render(layout)
	if err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: settings: %w", err)
	}
	if err := settings.Apply(m.ctx, nil, cfgDir, b.Config); err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: settings: %w", err)
	}
	if err := settings.Apply(m.ctx, nil, dir, b.Project); err != nil {
		return settings.Launch{}, nil, fmt.Errorf("worker: settings: %w", err)
	}
	return b.Launch, allow, nil
}

// record writes the terminal to the worker's recording until it ends.
func (m *Manager) record(ctx context.Context, id string, sess *interactive.Session) {
	defer m.wg.Done()
	defer m.hub.End(id)
	// Runs before the viewers are told, and after the writer is closed.
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if j := m.workers[id]; j != nil {
			j.recording = false
		}
	}()
	w, err := recording.Open(m.RecordingDir(id), recording.WithMaxBytes(m.cfg.MaxRecordingBytes))
	if err != nil {
		m.cfg.Log.Warn("worker: recording", "worker", id, "err", err)
		return
	}
	// The job may be gone (released) by the time either runs.
	m.mu.Lock()
	if j := m.workers[id]; j != nil {
		j.rec = w
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if j := m.workers[id]; j != nil && j.rec == w {
			j.rec = nil
		}
		m.mu.Unlock()
		_ = w.Close()
	}()
	if err := sess.Record(ctx, w, interactive.RecordTo(&m.hub, id)); err != nil && ctx.Err() == nil {
		m.cfg.Log.Warn("worker: recording", "worker", id, "err", err)
	}
}

// watch follows the worker's state and reports its turns, dialogs and end.
func (m *Manager) watch(ctx context.Context, id string, sess *interactive.Session) {
	defer m.wg.Done()
	ended := false
	for ev, err := range sess.Events(ctx) {
		if err != nil {
			if ctx.Err() == nil {
				m.cfg.Log.Warn("worker: events", "worker", id, "err", err)
			}
			break
		}
		switch ev.Kind {
		case interactive.EventState:
			m.state(id, ev.State)
		case interactive.EventTurn:
			m.mu.Lock()
			j := m.workers[id]
			was := j.info.Phase
			j.info.Turn, j.info.Phase, j.info.Blocked = ev.State.Turn, string(ev.State.Phase), string(ev.State.Kind)
			snap := j.snapshot()
			m.mu.Unlock()
			if ev.State.Phase != interactive.PhaseBlocked {
				m.emit(Event{Kind: EventTurn, Worker: snap})
				// The turn is told as one that waits for its next message: a
				// next one that has begun already is told after it.
				was = ""
			}
			m.worksAgain(was, snap)
		case interactive.EventTitle:
			m.mu.Lock()
			m.workers[id].info.Title = ev.Title
			m.mu.Unlock()
		case interactive.EventFinished:
			m.finish(id, ev.End, "")
			ended = true
		}
		if ended {
			break
		}
	}
	if !ended {
		m.finish(id, nil, "lost")
	}
}

// state records a state change; entering a dialog other than a permission
// the hook answers is reported.
func (m *Manager) state(id string, st interactive.State) {
	m.mu.Lock()
	j := m.workers[id]
	was := j.info.Phase
	j.info.Phase, j.info.Blocked, j.info.Turn = string(st.Phase), string(st.Kind), max(j.info.Turn, st.Turn)
	snap := j.snapshot()
	hookAsks := len(j.pending) > 0
	m.mu.Unlock()
	if st.Phase == interactive.PhaseBlocked && was != PhaseBlocked && (st.Kind != core.BlockedPermission || !hookAsks) {
		m.emit(Event{Kind: EventBlocked, Worker: snap})
	}
	m.worksAgain(was, snap)
}

// worksAgain reports a worker whose phase was was and is working now.
func (m *Manager) worksAgain(was string, now Info) {
	if was != PhaseWorking && now.Phase == PhaseWorking && now.Live() {
		m.emit(Event{Kind: EventWorking, Worker: now})
	}
}

func (m *Manager) finish(id string, end *core.TerminalEnd, reason string) {
	m.mu.Lock()
	j := m.workers[id]
	if j == nil || !j.info.Live() {
		m.mu.Unlock()
		return
	}
	now := m.cfg.Now().UTC()
	j.info.Ended, j.info.Phase = &now, PhaseFinished
	if end != nil {
		j.info.ExitCode, j.info.Reason = end.ExitCode, string(end.Reason)
	}
	if j.info.Reason == "" {
		j.info.Reason = reason
	}
	if j.stopping {
		j.info.Reason = "stopped"
	}
	for _, r := range j.pending {
		select {
		case r.ch <- decision{why: "the worker ended"}:
		default:
		}
	}
	j.pending = map[string]*request{}
	take := m.release(j)
	snap := j.snapshot()
	m.mu.Unlock()
	if take != nil {
		_ = take.Close()
	}
	m.hooks.Unregister(id)
	m.save(snap)
	m.emit(Event{Kind: EventFinished, Worker: snap})
}

// TakeoverIdle is how long a takeover lasts without input before the
// terminal is handed back.
const TakeoverIdle = 10 * time.Minute

// TakeOver attaches a person (by) to a live worker's terminal: Input then
// types into it, and the brain does not (Send is refused) until HandBack,
// the worker's end, or TakeoverIdle without input. The output goes on in
// the recording.
func (m *Manager) TakeOver(ctx context.Context, id, by string) (Info, error) {
	j, err := m.live(id)
	if err != nil {
		return Info{}, err
	}
	m.mu.Lock()
	if j.info.TakenBy != "" {
		m.mu.Unlock()
		return Info{}, ErrTakenOver
	}
	j.info.TakenBy = by // claimed before attaching, so two takeovers can't race
	m.mu.Unlock()
	st, err := j.sess.Takeover(ctx)
	if err != nil {
		m.mu.Lock()
		j.info.TakenBy = ""
		m.mu.Unlock()
		if errors.Is(err, interactive.ErrFinished) {
			return Info{}, ErrFinished
		}
		return Info{}, fmt.Errorf("worker: takeover: %w", err)
	}
	go func() { // the output is in the recording; drain this copy
		for {
			if _, err := st.Next(m.ctx); err != nil {
				return
			}
		}
	}()
	m.mu.Lock()
	j.take = st
	j.takeIdle = time.AfterFunc(TakeoverIdle, func() { _, _ = m.HandBack(id, by) })
	snap := j.snapshot()
	m.mu.Unlock()
	m.save(snap)
	m.emit(Event{Kind: EventTakeover, Worker: snap})
	return snap, nil
}

// Input types data (keystrokes, as a terminal sends them) into a terminal
// by has taken over.
func (m *Manager) Input(id, by, data string) error {
	j, err := m.live(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	st := j.take
	if st == nil || j.info.TakenBy != by {
		m.mu.Unlock()
		return ErrNotTaken
	}
	j.takeIdle.Reset(TakeoverIdle)
	m.mu.Unlock()
	if _, err := st.Write([]byte(data)); err != nil {
		return fmt.Errorf("worker: input: %w", err)
	}
	return nil
}

// HandBack ends by's takeover; the brain may type again.
func (m *Manager) HandBack(id, by string) (Info, error) {
	m.mu.Lock()
	j := m.workers[id]
	if j == nil {
		m.mu.Unlock()
		return Info{}, ErrNotFound
	}
	if j.take == nil || j.info.TakenBy != by {
		m.mu.Unlock()
		return Info{}, ErrNotTaken
	}
	take := m.release(j)
	snap := j.snapshot()
	m.mu.Unlock()
	_ = take.Close()
	m.save(snap)
	m.emit(Event{Kind: EventHandback, Worker: snap})
	return snap, nil
}

// release ends j's takeover and returns its stream to close. m.mu is held.
func (m *Manager) release(j *job) *core.Stream {
	st := j.take
	if j.takeIdle != nil {
		j.takeIdle.Stop()
	}
	j.take, j.takeIdle, j.info.TakenBy = nil, nil, ""
	return st
}

// Screen returns the text on the worker's screen, with history lines of
// scrollback.
func (m *Manager) Screen(ctx context.Context, id string, history int) (string, error) {
	j, err := m.live(id)
	if err != nil {
		return "", err
	}
	s, err := j.sess.Screen(ctx, history)
	if err != nil {
		return "", fmt.Errorf("worker: read: %w", err)
	}
	return s.Text, nil
}

// Send types a message for the worker; it is queued when the worker is
// working.
func (m *Manager) Send(ctx context.Context, id, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("worker: empty message")
	}
	j, err := m.live(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	taken := j.info.TakenBy != ""
	m.mu.Unlock()
	if taken {
		return ErrTakenOver
	}
	if _, err := j.sess.Send(ctx, text, interactive.GateQueued); err != nil {
		return fmt.Errorf("worker: send: %w", err)
	}
	return nil
}

// Stop interrupts the worker and ends it.
func (m *Manager) Stop(ctx context.Context, id string) (Info, error) {
	j, err := m.live(id)
	if err != nil {
		return Info{}, err
	}
	m.mu.Lock()
	j.stopping = true
	m.mu.Unlock()
	end, err := j.sess.Stop(ctx, m.cfg.StopGrace)
	if err != nil {
		return Info{}, fmt.Errorf("worker: stop: %w", err)
	}
	m.finish(id, &end, "")
	return m.Get(id)
}

// Decide answers a permission request: allow or deny it, and with always
// allow its kind for the rest of the job (a Claude Code session rule).
func (m *Manager) Decide(id, permission string, allow, always bool) error {
	m.mu.Lock()
	j, ok := m.workers[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	r, ok := j.pending[permission]
	if !ok {
		m.mu.Unlock()
		return ErrNoPerm
	}
	delete(j.pending, permission)
	m.mu.Unlock()
	r.ch <- decision{allow: allow, always: always && allow}
	return nil
}

// ancestorMemory lists the memory files Claude Code would load from the
// folders above dir, for claudeMdExcludes.
func ancestorMemory(dir string) []string {
	var out []string
	for d := filepath.Dir(filepath.Clean(dir)); ; d = filepath.Dir(d) {
		out = append(out, filepath.Join(d, "CLAUDE.md"), filepath.Join(d, "CLAUDE.local.md"),
			filepath.Join(d, ".claude", "CLAUDE.md"), filepath.Join(d, ".claude", "rules", "**"))
		if filepath.Dir(d) == d {
			return out
		}
	}
}
