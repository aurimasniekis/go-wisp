package brain

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/cron"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// DefaultAskWait is how long a question waits for an answer, by urgency.
var DefaultAskWait = map[string]time.Duration{
	UrgencyHigh:   10 * time.Minute,
	UrgencyNormal: 30 * time.Minute,
	UrgencyLow:    24 * time.Hour,
}

// Config configures a Supervisor.
type Config struct {
	// Operator is the trace id of every item.
	Operator string
	// Clock is the time source; the system clock when nil.
	Clock clock.Clock
	// Location is the operator's time zone, an IANA location; UTC when nil.
	Location *time.Location
	Engine   Engine
	Model    string
	// PromptRef names the stored version of Prompt ("brain@2"), for the
	// session items.
	PromptRef string
	// Prompt replaces the embedded brain prompt when set.
	Prompt string
	// Tools returns the MCP servers, besides "brain", for a session.
	Tools func(thread string) map[string]*mcp.Server
	// Skills are SKILL.md documents by name, given to every session.
	Skills   map[string]string
	Routines []Routine
	// OnNote receives every note for the Front: a turn's notes together
	// when the turn ends, a question, call or urgent note at once (with
	// what the outbox held before it). It must not block for long; it may
	// call Task (an answer) at once.
	OnNote func(...front.Note)
	// Place is where the operator reads and writes on a source of the Front's
	// (front.Catalog.Place); when nil each source is a place of its own.
	Place func(source string) string
	// ByPlace, when set, says whether every question counts as asked only where
	// it has arrived (Supervisor.Seen): the operator uses the iOS app, so an
	// answered question can still look open in another place. It never turns
	// back to false. An error counts as true. It must not ask the live assistants.
	ByPlace func(context.Context) (bool, error)
	Sink    trace.Sink
	// KeepWarm keeps a session's process between wakes; otherwise it ends
	// after every turn and the next wake resumes the conversation.
	KeepWarm bool
	// AskWait is how long a question waits, by urgency; DefaultAskWait
	// fills the urgencies it leaves out.
	AskWait map[string]time.Duration
	// TurnTimeout bounds one turn; zero means 10 minutes.
	TurnTimeout time.Duration
	// ParallelTurns is how many sessions may be in a turn at once; the
	// others wait in line. Zero means no limit.
	ParallelTurns int
	// Workers runs the sessions' workers; without it sessions have no
	// worker tools.
	Workers Workers
	// Attachments are the files the operator sent; nil leaves out the
	// attachment tool.
	Attachments Attachments
	// Store keeps the sessions across restarts; nil keeps them in memory.
	Store Store
	// MCP names every MCP server the engine gives sessions.
	MCP []string
	// ServiceTools returns the tool names of the MCP servers, by server,
	// for the advisor; nil leaves them out.
	ServiceTools func() map[string][]string
	// Memory is the operator's memory (docs/memory.md); nil gives sessions
	// none, and no memory tools.
	Memory Memory
	// AdvisorModel is the stuck tool's advisor's model;
	// DefaultAdvisorModel when empty.
	AdvisorModel string
	Log          *slog.Logger
}

// Store keeps an operator's sessions across restarts ("Stored state" in
// docs/brain.md).
type Store interface {
	// Load returns the stored sessions, oldest first.
	Load(ctx context.Context) ([]SessionView, error)
	// Save writes sessions, replacing those of the same thread.
	Save(ctx context.Context, sessions []SessionView) error
}

// restartWait is how long Close waits for cut turns to wind down before it
// saves the sessions a last time.
var restartWait = 5 * time.Second // a variable for the tests

// saveWait is how long one save of the sessions may take.
const saveWait = 30 * time.Second

// ErrClosing says a task or wake came after Close had saved the sessions
// for the last time: it was not taken. The API answers it as unavailable, to
// be sent again.
var ErrClosing = errors.New("after the last save")

// errNotTaken is what Task and Wake refuse with. It wraps ErrClosing, which
// is a value of its own: apperr errors match each other by their code.
var errNotTaken = apperr.Wrap(apperr.CodeUnavailable, ErrClosing, "brain: shutting down, not taken")

// Supervisor owns the brain sessions of one operator: it routes wakes,
// runs turns and keeps what sessions hold. It is safe for concurrent use.
type Supervisor struct {
	cfg    Config
	prompt string
	zone   string
	kick   chan struct{}
	placed atomic.Bool // Config.ByPlace has said yes

	mu       sync.Mutex
	sessions map[string]*session
	order    []string
	routines []*routine
	batch    int
	// active counts the sessions in a turn; line are those whose turn waits
	// for one of them to end (Config.ParallelTurns), first come first.
	active int
	line   []*session
	// passed counts the turns of jobs the operator waits for that started ahead
	// of another in line (nextInLine).
	passed int
	// lastRetry is when a retry of a failed start last began.
	lastRetry time.Time
	idle      chan struct{}
	closed    bool
	// sealed says the last save has its sessions: what came later would be
	// lost, so Task and Wake refuse it.
	sealed   bool
	ctx      context.Context
	cancel   context.CancelFunc
	unlisten func()

	// dirty are the threads to save; dmu guards it and is never held while
	// taking mu.
	saving    sync.Mutex // held while sessions are saved, before every other lock
	dmu       sync.Mutex
	dirty     map[string]bool
	saveKick  chan struct{}
	saveStop  chan struct{}
	saverDone chan struct{}
	stopSaver sync.Once
}

type routine struct {
	Routine
	sched cron.Schedule
	next  time.Time
}

type session struct {
	thread, purpose, origin, routine string
	started                          time.Time
	state                            string
	subs                             []Sub
	watches                          []Watch
	timers                           []Timer
	question                         *Question
	// answer is the wake that answered the last question: the same message may
	// be heard twice (answeredWith). Not stored: a restart drops every
	// permission it could take back.
	answer Wake
	// viaReminder is the last wake that replied to a reminder, as it came, and
	// viaQuestion the note of the question it was taken for (repliesTo).
	viaReminder Wake
	viaQuestion string
	// latest are the last words the operator wrote, of those that came: words
	// written before them that come later were overtaken (hear). Not stored: a
	// restart ends the workers and with them their requests, and a question
	// about a new one is shown later than such words were written.
	latest                          Wake
	claudeID, model                 string
	conv                            Conversation
	queue                           []Wake
	running, finished, autoFinished bool
	// inLine says the session is in Supervisor.line.
	inLine bool
	// waitSince is when the operator began to wait for the turn it is in line
	// for, zero when they don't. notice withdraws the word to them that it
	// waits, nil while none was said for this wait (line.go).
	waitSince time.Time
	notice    *atomic.Bool
	// joined says a message of the operator came while it was in line.
	joined            bool
	summary, outcome  string
	turns, notes, seq int
	costUSD           float64
	lastErr           string
	// span is the running turn's id: the span of the items it causes.
	span string
	// memRev is the memory revision the session last saw.
	memRev string
	// outbox holds the running turn's notes for the Front.
	outbox []front.Note
	// workers are the session's live workers, by id.
	workers map[string]bool
	// reported are workers that reported since their last turn ended.
	reported map[string]bool
	// perms are the workers' permission requests a turn was told of, by
	// "worker/request".
	perms map[string]permission
	// givenUp is when the operator was shown the last question that was
	// closed without an answer; zero once they wrote something after it. Until
	// then their next words may answer that one.
	givenUp time.Time
	// unshown are the notes of such questions the Front had not passed on: it
	// may still do so, after a restart too.
	unshown []string
	// stored is the open question as it was restored, when it says nothing of
	// being shown (see hear).
	stored *Question
	// interrupted says shutting down cut its last turn.
	interrupted bool
	// inflight are the running turn's wakes, kept when the turn is cut so
	// a restart gives them again.
	inflight []Wake
	// unseen are the wakes of turns whose start failed: no model saw them,
	// so the next turn gets them again.
	unseen []Wake
	// tries is how many retries of a failed start were scheduled, retryAt
	// when the next one is due (retry.go).
	tries   int
	retryAt time.Time
	// starting says the running turn's process is not there yet: its wakes
	// are saved as pending.
	starting bool
	// stopped are the workers Close stopped, saved so the restored session
	// hears of it.
	stopped []string
	// advised is how often it asked the advisor; adviceSeq numbers the
	// advisor's runs.
	advised, adviceSeq int
	// owed says the operator's words came and no note answered them yet;
	// rescue is why the session needs rescuing after its turn, rescued how
	// often it was.
	owed    bool
	rescue  string
	rescued int
	// turnOwes is owed for the running turn's own words: a message that
	// waits behind the turn doesn't set it.
	turnOwes bool
	// informed says a note other than a question told the operator something since
	// the last expired question.
	informed bool
	// unsaid is what owed, turnOwes and informed were before the first note in
	// outbox: withdrawing the notes brings it back.
	unsaid struct{ owed, turnOwes, informed bool }
	// ranOut is the last question closed without an answer, and since the first
	// words the operator wrote after that (Supervisor.rival). answerTo is the
	// question that answer answered.
	ranOut struct {
		text  string
		at    time.Time
		since Wake
		q     *Question // nil when it isn't known, as after a restart
	}
	answerTo string
	// closed is the last question that was closed, and closedAt when: as the
	// words that answered it were written. Words from before may still wait, here
	// or in another session (Supervisor.rival). Not stored: a restart ends the
	// requests.
	closed   *Question
	closedAt time.Time
	// rescuing says the running turn is a rescue.
	rescuing bool
	// rescueID is the id of the wake that rescue becomes.
	rescueID string
	// history is the session's record for the advisor, under hmu (emit runs
	// with and without s.mu).
	hmu     sync.Mutex
	history []string
}

// New returns a Supervisor. Call Run to fire timers on the clock.
func New(cfg Config) (*Supervisor, error) {
	if cfg.Engine == nil {
		return nil, errors.New("brain: no engine")
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System()
	}
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	if cfg.Sink == nil {
		cfg.Sink = trace.Discard
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.TurnTimeout == 0 {
		cfg.TurnTimeout = 10 * time.Minute
	}
	wait := maps.Clone(DefaultAskWait)
	if err := checkAskWait(cfg.AskWait); err != nil {
		return nil, err
	}
	maps.Copy(wait, cfg.AskWait)
	cfg.AskWait = wait
	s := &Supervisor{cfg: cfg, prompt: cfg.Prompt, zone: cfg.Location.String(), kick: make(chan struct{}, 1), sessions: map[string]*session{}}
	if s.prompt == "" {
		s.prompt = Prompt
	}
	now := cfg.Clock.Now()
	for _, r := range cfg.Routines {
		if err := r.Check(); err != nil {
			return nil, err
		}
		rt := &routine{Routine: r}
		if r.Cron != "" {
			sc, err := s.schedule(r.Cron)
			if err != nil {
				return nil, fmt.Errorf("brain: routine %q: %w", r.ID, err)
			}
			rt.sched, rt.next = sc, sc.Next(now).UTC()
		}
		s.routines = append(s.routines, rt)
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	// Listening first: restoring starts turns, and they may start workers.
	if cfg.Workers != nil {
		s.unlisten = cfg.Workers.Listen(cfg.Operator, s.onWorker)
	}
	if cfg.Store != nil {
		if err := s.restore(); err != nil {
			if s.unlisten != nil {
				s.unlisten()
			}
			return nil, err
		}
	}
	return s, nil
}

// restore loads the stored sessions: idle, waiting or done as they were,
// with their holds, open question and conversation (resumed at the next
// wake). A session whose last turn was cut, or whose workers stopped with
// the restart, is woken to say so.
func (s *Supervisor) restore() error {
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	saved, err := s.cfg.Store.Load(ctx)
	if err != nil {
		return fmt.Errorf("brain: restore: %w", err)
	}
	s.dirty, s.saveKick, s.saveStop, s.saverDone = map[string]bool{}, make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	s.mu.Lock()
	s.batch++
	var woken []*session
	for _, v := range saved {
		if _, ok := s.sessions[v.Thread]; ok || v.Thread == "" {
			continue
		}
		ss := &session{thread: v.Thread, purpose: v.Purpose, origin: v.Origin, routine: v.Routine, started: v.Started,
			state: v.State, subs: v.Subs, watches: v.Watches, timers: v.Timers, question: v.Question, claudeID: v.ClaudeID,
			model: s.cfg.Model, summary: v.Summary, turns: v.Turns, notes: v.Notes, costUSD: v.CostUSD, lastErr: v.Error,
			tries: v.Retries, owed: v.Owed, givenUp: v.GivenUp, unshown: v.Unshown}
		ss.ranOut.text, ss.ranOut.at = v.RanOut, v.RanOutAt
		ss.informed = v.State == StateDone && !v.Owed && v.Notes > 0 && !gaveUp(v.Summary)
		// A rescue that waits is the session's one, after a restart too.
		if slices.ContainsFunc(v.Pending, func(w Wake) bool { return w.Origin == OriginRescue }) {
			ss.rescued = MaxRescue
		}
		switch {
		case ss.state == StateQueued && ss.question != nil:
			ss.state = StateWaiting
		case ss.state == StateQueued:
			ss.state = StateIdle
		case ss.state == StateActive || ss.state == StateWaiting && ss.question == nil:
			// Active: wisp stopped without saving the end of its turn.
			v.Interrupted = v.Interrupted || ss.state == StateActive
			ss.state = StateIdle
		case ss.state == StateDone:
			ss.finished = true
		}
		// A cut turn is counted only when it returns, so a first one that never
		// did is counted here: it may have acted.
		if v.Interrupted && ss.turns == 0 {
			ss.turns = 1
		}
		if q := ss.question; q != nil && q.Shown.IsZero() {
			ss.stored = q
		}
		// Saved words don't say which were heard before the stop, so none
		// written before the restart clears a question that was open or given
		// up: the next request is asked about once more.
		if now := s.now(); (ss.question != nil || !ss.givenUp.IsZero()) && now.After(ss.givenUp) {
			ss.givenUp = now
		}
		s.sessions[ss.thread] = ss
		s.order = append(s.order, ss.thread)
		var why []string
		if v.Interrupted {
			why = append(why, "Wisp restarted while your last turn ran, so it was cut short: check what was done before you go on.")
		}
		if len(v.Workers) > 0 {
			why = append(why, fmt.Sprintf("Wisp restarted and stopped your workers (%s): start new ones if their work is not done.", strings.Join(v.Workers, ", ")))
		}
		// A session that waits for a retry keeps its wakes as they are.
		waiting := !v.RetryAt.IsZero() && !v.Interrupted && !ss.finished
		if waiting {
			ss.unseen = v.Pending
			// A clock set back must not put the retry off for long.
			ss.retryAt = v.RetryAt
			if latest := s.now().Add(retryDelays[len(retryDelays)-1]); ss.retryAt.After(latest) {
				ss.retryAt = latest
			}
		} else if len(v.Pending) > 0 {
			why = append(why, "What woke you and was not done follows again.")
		}
		// A finished session is loaded only to be reopened by a later wake:
		// saying so on every restart would only fill its record.
		if !ss.finished || v.Interrupted || len(v.Workers) > 0 {
			s.emit(ss, "brain.restored", ss.waitsFor(map[string]any{"state": ss.state, "claude_id": ss.claudeID, "interrupted": v.Interrupted, "workers": v.Workers}))
		}
		if len(why) > 0 && ss.state != StateFailed {
			s.enqueue(ss, Wake{Origin: OriginRestart, Text: strings.Join(why, " ")}, "restart")
			again := v.Pending
			if waiting {
				again = nil
			}
			for _, w := range again {
				// A new id: the first one's items are kept.
				w.Data = maps.Clone(w.Data)
				if w.Data == nil {
					w.Data = map[string]any{}
				}
				w.Data["again"] = w.ID
				w.ID = ""
				s.enqueue(ss, w, "restart")
			}
			if !ss.finished {
				woken = append(woken, ss)
			}
		}
	}
	// Sessions with the operator's words start now, and one of the others;
	// the rest are retries due now, which Tick spaces out.
	now := s.now()
	for _, ss := range woken {
		switch {
		case !ss.retryAt.IsZero():
			ss.unseen, ss.queue = append(ss.unseen, ss.queue...), nil
		case ss.waitedFor():
		case s.lastRetry.IsZero():
			s.lastRetry = now
		default:
			ss.unseen, ss.queue, ss.retryAt = append(ss.unseen, ss.queue...), nil, now
		}
	}
	s.endBatch()
	s.mu.Unlock()
	go s.saver()
	return nil
}

// markDirty queues ss to be saved. s.mu may be held.
func (s *Supervisor) markDirty(ss *session) {
	if s.dirty == nil || ss == nil {
		return
	}
	s.dmu.Lock()
	s.dirty[ss.thread] = true
	s.dmu.Unlock()
	select {
	case s.saveKick <- struct{}{}:
	default:
	}
}

// saver writes dirty sessions until Close stops it, then once more.
func (s *Supervisor) saver() {
	defer close(s.saverDone)
	for {
		select {
		case <-s.saveKick:
			s.save(context.Background(), false)
		case <-s.saveStop:
			s.save(context.Background(), true)
			return
		}
	}
}

// saveNow returns once ss is saved as it is, or the save failed. Close cuts it,
// or a stop would wait for every turn that begins: its last save has them all.
func (s *Supervisor) saveNow(ss *session) {
	if s.dirty != nil {
		s.markDirty(ss)
		s.save(s.ctx, false)
	}
}

// save writes the dirty sessions' current state; the last save writes every
// session's and seals the Supervisor. One runs at a time, so that an older
// state never replaces a newer one.
func (s *Supervisor) save(ctx context.Context, last bool) {
	s.saving.Lock()
	defer s.saving.Unlock()
	if ctx.Err() != nil {
		return
	}
	s.dmu.Lock()
	threads := slices.Collect(maps.Keys(s.dirty))
	clear(s.dirty)
	s.dmu.Unlock()
	if len(threads) == 0 && !last {
		return
	}
	s.mu.Lock()
	if s.sealed {
		s.mu.Unlock()
		return // a turn that outlived the last save
	}
	if last {
		// Under the same lock as the views: a message is either in them or
		// refused.
		threads, s.sealed = slices.Clone(s.order), true
	}
	views := make([]SessionView, 0, len(threads))
	for _, th := range threads {
		if ss, ok := s.sessions[th]; ok {
			views = append(views, s.view(ss))
		}
	}
	s.mu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, saveWait)
	defer cancel()
	if err := s.cfg.Store.Save(wctx, views); err != nil {
		if ctx.Err() == nil {
			s.cfg.Log.Error("brain: saving sessions failed", "err", err)
		}
		s.dmu.Lock()
		for _, th := range threads {
			s.dirty[th] = true // the next change retries
		}
		s.dmu.Unlock()
	}
}

func checkAskWait(w map[string]time.Duration) error {
	for k, v := range w {
		if _, ok := DefaultAskWait[k]; !ok || v <= 0 {
			return fmt.Errorf("brain: ask wait %q=%s: use low, normal or high with a positive duration", k, v)
		}
	}
	return nil
}

// Check reports what is wrong with r.
func (r Routine) Check() error {
	n := 0
	if r.Cron != "" {
		n++
		if _, err := cron.Parse(r.Cron, ""); err != nil {
			return fmt.Errorf("brain: routine %q: %w", r.ID, err)
		}
	}
	if r.Subject != "" {
		n++
	}
	if r.State != "" {
		n++
		if err := checkCond(r.Cond); err != nil {
			return fmt.Errorf("brain: routine %q: %w", r.ID, err)
		}
	}
	if n != 1 || r.ID == "" || r.Description == "" {
		return fmt.Errorf("brain: routine %q: needs an id, a description and exactly one of cron, subject, state", r.ID)
	}
	return nil
}

func (s *Supervisor) schedule(spec string) (cron.Schedule, error) {
	if s.zone == "UTC" {
		return cron.Parse(spec, "")
	}
	return cron.Parse(spec, s.zone)
}

// Close cancels running turns and stops every session's process.
func (s *Supervisor) Close() error {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	if s.unlisten != nil {
		s.unlisten()
	}
	for _, ss := range s.sessions {
		if len(ss.workers) > 0 {
			ss.stopped = slices.Sorted(maps.Keys(ss.workers))
		}
		s.stopWorkers(ss) // nothing would hear from them
	}
	var convs []Conversation
	for _, ss := range s.sessions {
		if ss.conv != nil && !ss.running {
			convs = append(convs, ss.conv)
			ss.conv = nil
		}
	}
	idle := s.idle
	running := s.active > 0
	s.mu.Unlock()
	var errs []error
	for _, c := range convs {
		errs = append(errs, c.Close())
	}
	if s.saveStop != nil {
		if running {
			select {
			case <-idle:
			case <-time.After(restartWait):
			}
		}
		s.mu.Lock()
		for _, ss := range s.sessions {
			if ss.running && ss.span != "" { // its turn outlived the wait
				if s.unfinished(ss) {
					ss.interrupted = true
				} else {
					s.endSession(ss)
					s.dropAsked(ss)
					ss.span, ss.inflight = "", nil
					ss.settle()
				}
			}
			s.markDirty(ss)
		}
		s.mu.Unlock()
		s.stopSaver.Do(func() { close(s.saveStop) })
		<-s.saverDone
	}
	return errors.Join(errs...)
}

// Run fires timers, question expiries and cron routines on the clock until
// ctx ends.
func (s *Supervisor) Run(ctx context.Context) {
	for {
		var due <-chan time.Time
		if next, ok := s.NextDue(); ok {
			due = s.cfg.Clock.After(max(next.Sub(s.now()), 0))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-due:
			s.Tick()
		}
	}
}

// wakeRun tells Run that what is due has changed.
func (s *Supervisor) wakeRun() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Supervisor) now() time.Time { return s.cfg.Clock.Now() }

// emit records an item. s.mu may be held.
func (s *Supervisor) emit(ss *session, typ string, data any, caused ...string) string {
	now := s.now()
	it := trace.Item{ID: trace.NewID(now), TS: now, Trace: s.cfg.Operator, Actor: trace.Actor{Kind: trace.ActorBrain},
		Type: typ, Data: data, CausedBy: caused}
	if ss != nil {
		it.Thread, it.Span = ss.thread, ss.span
		it.Actor.Model, it.Actor.Session = ss.model, ss.claudeID
		if typ != "brain.tool_call" { // it changes nothing that is saved, and a turn can have many
			s.markDirty(ss) // every change of a session emits an item
		}
		ss.remember(typ, data)
	}
	s.cfg.Sink.Emit(it)
	return it.ID
}

// --- inputs ---

// Task takes a task from the Front: a new job (New, with a thread id and an
// session) or an answer or change for a job's thread.
func (s *Supervisor) Task(t front.Task) error {
	w := Wake{Origin: OriginFront, Thread: t.Thread, Text: t.Text, Said: t.Said, At: t.At, ReplyTo: t.ReplyTo, Place: s.place(front.InChat(t.Source, t.Chat)), Forwarded: t.Forwarded, ByOther: t.ByOther}
	if w.At.After(s.now()) {
		w.At = time.Time{} // another machine's clock: now
	}
	if t.Re != "" {
		w.Data = map[string]any{"re": t.Re}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return errNotTaken
	}
	if t.New {
		if t.Thread == "" {
			return errors.New("brain: a new task needs a thread id")
		}
		if _, ok := s.sessions[t.Thread]; ok {
			return fmt.Errorf("brain: thread %s already exists", t.Thread)
		}
		ss := s.newSession(t.Thread, t.Text, OriginFront, "")
		s.enqueue(ss, w, "new")
		return nil
	}
	ss, ok := s.sessions[t.Thread]
	if !ok {
		s.unrouted(w, "unknown thread")
		return fmt.Errorf("brain: unknown thread %q", t.Thread)
	}
	s.enqueue(ss, w, "thread")
	return nil
}

// Wake delivers a wake from the API or elsewhere: to its thread when it has
// one, otherwise like an event on its subject.
func (s *Supervisor) Wake(w Wake) error {
	if w.Origin == "" {
		w.Origin = OriginAPI
	}
	if w.Thread == "" {
		if w.Subject == "" {
			return errors.New("brain: a wake needs a thread or a subject")
		}
		if !s.event(Event{Subject: w.Subject, At: s.now(), Data: w.Data}, w.Origin, w.Text) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.sealed {
				return errNotTaken
			}
			s.unrouted(w, "no subscription or routine")
			return errors.New("brain: nothing subscribed to " + w.Subject)
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return errNotTaken
	}
	ss, ok := s.sessions[w.Thread]
	if !ok {
		s.unrouted(w, "unknown thread")
		return fmt.Errorf("brain: unknown thread %q", w.Thread)
	}
	s.enqueue(ss, w, "thread")
	return nil
}

// OnEvent routes a Pulse event to subscriptions and routines.
func (s *Supervisor) OnEvent(e Event) { s.event(e, OriginEvent, "") }

func (s *Supervisor) event(e Event, origin, text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return false // nothing would save what it changes
	}
	hit := false
	for _, th := range s.order {
		ss := s.sessions[th]
		if ss.state == StateDone || ss.state == StateFailed {
			continue
		}
		for i, sub := range ss.subs {
			if !Match(sub.Subject, e.Subject) || !sub.Filter.Matches(e) {
				continue
			}
			hit = true
			if sub.Once {
				ss.subs = slices.Delete(ss.subs, i, i+1)
			}
			s.emit(ss, "brain.hold", map[string]any{"event": "fired", "kind": HoldSub, "hold": sub, "ended": sub.Once})
			s.enqueue(ss, Wake{Origin: origin, Subject: e.Subject, Text: text, Data: e.Data, Ref: sub.ID, Note: sub.Note, At: e.At}, "subscription "+sub.ID)
			break // one wake per session per event
		}
	}
	for _, r := range s.routines {
		if r.Subject == "" || !Match(r.Subject, e.Subject) || !r.Filter.Matches(e) {
			continue
		}
		hit = true
		s.startRoutine(r, Wake{Origin: OriginRoutine, Subject: e.Subject, Text: text, Data: e.Data, At: e.At})
	}
	return hit
}

// OnState routes a Pulse state change to watches and routines.
func (s *Supervisor) OnState(old, cur State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := map[string]any{"name": cur.Name, "from": old.Value, "to": cur.Value}
	for _, th := range s.order {
		ss := s.sessions[th]
		if ss.state == StateDone || ss.state == StateFailed {
			continue
		}
		for i, wt := range ss.watches {
			if wt.Name != cur.Name || !condMatch(wt.Cond, old.Value, cur.Value) {
				continue
			}
			if wt.Once {
				ss.watches = slices.Delete(ss.watches, i, i+1)
			}
			s.emit(ss, "brain.hold", map[string]any{"event": "fired", "kind": HoldWatch, "hold": wt, "ended": wt.Once})
			s.enqueue(ss, Wake{Origin: OriginState, Subject: cur.Name, Data: data, Ref: wt.ID, Note: wt.Note, At: cur.Since}, "watch "+wt.ID)
			break
		}
	}
	for _, r := range s.routines {
		if r.State == cur.Name && condMatch(r.Cond, old.Value, cur.Value) {
			s.startRoutine(r, Wake{Origin: OriginRoutine, Subject: cur.Name, Data: data, At: cur.Since})
		}
	}
}

// Tick fires what is due: timers, question expiries, cron routines and the word
// that a job waits. Run calls it; tests with a fake clock may call it directly.
func (s *Supervisor) Tick() {
	now := s.now()
	s.mu.Lock()
	s.batch++
	for _, th := range s.order {
		ss := s.sessions[th]
		if ss.state == StateDone || ss.state == StateFailed {
			continue
		}
		if q := ss.question; q != nil && !q.Expires.After(now) && !ss.answerQueued() {
			s.expire(ss, q)
		}
		var keep []Timer
		for _, t := range ss.timers {
			if t.At.After(now) {
				keep = append(keep, t)
				continue
			}
			repeat := false
			if t.Cron != "" {
				if sc, err := s.schedule(t.Cron); err == nil {
					t.At, repeat = sc.Next(now).UTC(), true
					keep = append(keep, t)
				}
			}
			s.emit(ss, "brain.hold", map[string]any{"event": "fired", "kind": HoldTimer, "hold": t, "ended": !repeat})
			s.enqueue(ss, Wake{Origin: OriginSchedule, Ref: t.ID, Note: t.Note, At: now}, "timer "+t.ID)
		}
		ss.timers = keep
		s.retryDue(ss, now)
	}
	for _, r := range s.routines {
		if r.Cron != "" && !r.next.IsZero() && !r.next.After(now) {
			at := r.next
			r.next = r.sched.Next(now).UTC()
			s.startRoutine(r, Wake{Origin: OriginRoutine, At: at, Data: map[string]any{"cron": r.Cron}})
		}
	}
	s.endBatch()
	notices := s.waitNotices(now)
	s.mu.Unlock()
	if s.cfg.OnNote != nil && len(notices) > 0 {
		s.cfg.OnNote(notices...)
	}
}

// expire closes an unanswered question and wakes its session to go with
// the default or drop what needed the answer. s.mu is held.
func (s *Supervisor) expire(ss *session, q *Question) {
	s.closeUnanswered(ss, q, "expired", fmt.Sprintf("No answer by %s to your question %q.", q.Expires.In(s.cfg.Location).Format("15:04"), q.Text), q.Expires)
}

// Withdraw closes the open questions of these notes without an answer: the
// operator deleted what showed them. Unlike a question that runs out, its default
// is not to be taken. A plain question whose answer already waits for the
// session's next turn stays open and is answered; a permission request closes
// at once all the same.
func (s *Supervisor) Withdraw(notes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batch++
	for _, th := range s.order {
		ss := s.sessions[th]
		if q := ss.question; q != nil && slices.Contains(notes, q.Note) && (len(q.Permissions) > 0 || !ss.answerQueued()) {
			s.closeUnanswered(ss, q, "dropped", fmt.Sprintf("Your question %q gets no answer: the operator deleted the chat that showed it.", q.Text), s.now())
		}
	}
	s.endBatch()
}

// closeUnanswered closes a question without an answer and tells its session so with
// text. s.mu is held.
func (s *Supervisor) closeUnanswered(ss *session, q *Question, outcome, text string, at time.Time) {
	ss.question = nil
	s.unanswered(ss, q)
	ss.closed, ss.closedAt = q, s.now()
	s.emit(ss, "brain.ask_end", map[string]any{"outcome": outcome, "question": q.Text, "default": q.Default, "note": q.Note})
	// Someone who deletes a chat may mean "forget it", so only a question that
	// ran out leads to its default.
	fallback := q.Default
	if outcome == "dropped" {
		fallback = ""
	}
	switch {
	case len(q.Permissions) > 0:
		text += fmt.Sprintf(" Deny what it asked for (decide_permission: %s), and tell the operator what was not done.", strings.Join(q.Permissions, ", "))
	case fallback != "":
		text += fmt.Sprintf(" Go with your default (%s), then tell the operator what you did.", fallback)
	default:
		text += " Drop what needed the answer, tell the operator what was not done, and finish."
	}
	aside := q.givenAgain()
	for i := range aside {
		aside[i].taken, aside[i].past = true, true // heard already: not to count as an answer now
	}
	s.enqueue(ss, Wake{Origin: OriginSchedule, Text: text, Ref: q.Note, At: at, expired: aside,
		Data: map[string]any{"question": q.Text, "default": fallback, "expired": true}}, "question expired")
}

// expired returns what the wakes among wakes that tell of a question's expiry
// say.
func expired(wakes []Wake) []string {
	var out []string
	for _, w := range wakes {
		if w.tellsExpiry() {
			out = append(out, w.Text)
		}
	}
	return out
}

// tellsExpiry says w tells that a question got no answer in time.
func (w Wake) tellsExpiry() bool { return w.Origin == OriginSchedule && w.Data["expired"] == true }

// answerQueued reports whether the operator's words wait for the session's
// next turn: its question is answered then, so it does not expire meanwhile.
// s.mu is held.
func (ss *session) answerQueued() bool {
	return slices.ContainsFunc(ss.queue, func(w Wake) bool { return w.Origin == OriginFront })
}

// NextDue returns when the next timer, question expiry, cron routine or word
// that a job waits is due.
func (s *Supervisor) NextDue() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best time.Time
	consider := func(t time.Time) {
		if best.IsZero() || t.Before(best) {
			best = t
		}
	}
	for _, ss := range s.sessions {
		if ss.state == StateDone || ss.state == StateFailed {
			continue
		}
		for _, t := range ss.timers {
			consider(t.At)
		}
		if ss.question != nil && !ss.answerQueued() {
			consider(ss.question.Expires)
		}
		if !ss.retryAt.IsZero() {
			consider(ss.retryAt)
		}
	}
	for _, r := range s.routines {
		if !r.next.IsZero() {
			consider(r.next)
		}
	}
	for _, ss := range s.line {
		if s.toTell(ss) {
			consider(ss.waitSince.Add(waitNotice))
		}
	}
	return best, !best.IsZero()
}

// Batch runs fn with session starts held back, so wakes delivered inside
// it (a burst of events) reach each session as one turn.
func (s *Supervisor) Batch(fn func()) {
	s.mu.Lock()
	s.batch++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.endBatch()
		s.mu.Unlock()
	}()
	fn()
}

// endBatch starts the sessions a batch held back. s.mu is held.
func (s *Supervisor) endBatch() {
	s.batch--
	if s.batch > 0 {
		return
	}
	// All are in line before any starts: the order is the line's (nextInLine),
	// also when it is made anew after a restart.
	s.batch++
	for _, th := range s.order {
		ss := s.sessions[th]
		if len(ss.queue) > 0 && !ss.running {
			s.launch(ss)
		}
	}
	s.batch--
	s.fill()
}

// Quiet waits until no session is running and nothing is queued.
func (s *Supervisor) Quiet(ctx context.Context) error {
	for {
		s.mu.Lock()
		if s.active == 0 {
			s.mu.Unlock()
			return nil
		}
		ch := s.idle
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// --- sessions ---

// newSession adds a session. s.mu is held.
func (s *Supervisor) newSession(thread, purpose, origin, routineID string) *session {
	ss := &session{thread: thread, purpose: purpose, origin: origin, routine: routineID,
		started: s.now(), state: StateIdle, model: s.cfg.Model}
	s.sessions[thread] = ss
	s.order = append(s.order, thread)
	s.emit(ss, "brain.session", map[string]any{"purpose": purpose, "origin": origin,
		"routine": routineID, "model": s.cfg.Model, "prompt_ref": s.cfg.PromptRef, "prompt": s.prompt, "mcp": s.cfg.MCP})
	return ss
}

// startRoutine starts a session for a routine, or gives w to the run that
// waits for a retry: on a schedule in place of what it had, else with it, as
// no event is like the other. s.mu is held.
func (s *Supervisor) startRoutine(r *routine, w Wake) {
	w.Ref, w.Note = r.ID, r.Description
	ss := s.waitingRun(r.ID)
	if ss == nil {
		ss = s.newSession(trace.NewID(s.now()), r.Description, OriginRoutine, r.ID)
	} else if w.Subject == "" {
		var gone []Wake
		old := func(x Wake) bool {
			if x.Origin != OriginRoutine || x.Subject != "" {
				return false
			}
			w.Heard = w.Heard || x.Heard
			gone = append(gone, x)
			return true
		}
		ss.unseen, ss.queue = slices.DeleteFunc(ss.unseen, old), slices.DeleteFunc(ss.queue, old)
		s.dropped(ss, gone, newerRun)
	}
	s.enqueue(ss, w, "routine "+r.ID)
}

// unrouted records a wake nothing wanted. s.mu is held.
func (s *Supervisor) unrouted(w Wake, why string) {
	if w.ID == "" {
		w.ID = trace.NewID(s.now())
	}
	s.emit(nil, "brain.unrouted", map[string]any{"wake": w, "why": why})
}

// enqueue queues w on ss and starts the session unless a batch holds it.
// s.mu is held.
func (s *Supervisor) enqueue(ss *session, w Wake, reason string) {
	if w.ID == "" {
		w.ID = trace.NewID(s.now())
	}
	if w.At.IsZero() {
		w.At = s.now()
	}
	w.Thread = ss.thread
	if (ss.state == StateDone || ss.state == StateFailed) && isMessage(w) {
		// A finished or failed thread stays addressable: the operator
		// following up, or an outside system delivering what the session
		// waited for, reopens it.
		ss.reopen()
	}
	if reason == "thread" && isMessage(w) {
		// A message starts the session: its retries stop, and begin again
		// if this start fails too.
		ss.tries, ss.retryAt = 0, time.Time{}
	}
	wid := s.emit(ss, "brain.wake", w)
	s.emit(ss, "brain.route", map[string]any{"wake": w.ID, "rule": reason}, wid)
	ss.queue = append(ss.queue, w)
	if w.Origin == OriginFront {
		ss.owed = true
	}
	if ss.inLine {
		ss.joined = ss.joined || w.Origin == OriginFront
		s.await(ss)
	}
	if s.batch == 0 && !ss.running {
		s.launch(ss)
	}
}

// launch puts ss in line for a turn, which starts at once when fewer than
// Config.ParallelTurns run. s.mu is held.
func (s *Supervisor) launch(ss *session) {
	if ss.inLine {
		return // its next turn takes what was queued since
	}
	if s.closed {
		return // what is queued is saved, for after the restart
	}
	if ss.state == StateFailed || ss.state == StateDone {
		s.dropped(ss, ss.queue, sessionEnded)
		ss.queue = nil
		return
	}
	s.wait(ss)
}

// wait puts ss at the end of the line and starts who may start. s.mu is
// held.
func (s *Supervisor) wait(ss *session) {
	s.line, ss.inLine = append(s.line, ss), true
	s.fill()
	if ss.inLine {
		ss.state = StateQueued
		s.markDirty(ss)
		s.await(ss)
	}
}

// fill starts sessions in line (nextInLine), as many as may run. Once closed
// it starts none: their wakes stay queued, and saved. s.mu is held.
func (s *Supervisor) fill() {
	for len(s.line) > 0 && !s.closed && s.batch == 0 && (s.cfg.ParallelTurns <= 0 || s.active < s.cfg.ParallelTurns) {
		i := s.nextInLine()
		ss := s.line[i]
		s.line = slices.Delete(s.line, i, i+1)
		ss.inLine, ss.running = false, true
		ss.waited()
		if s.idle == nil {
			s.idle = make(chan struct{})
		}
		s.active++
		go s.run(ss)
	}
}

func (s *Supervisor) run(ss *session) {
	for ran := false; ; ran = true {
		byPlace := s.byPlace()
		s.mu.Lock()
		if ss.finished && len(ss.queue) > 0 {
			s.dropAsked(ss) // it came as the session ended
		}
		// With others in line a session runs one turn, then goes behind them.
		again := len(ss.queue) > 0 && !s.closed && ss.state != StateFailed
		if !again || ran && len(s.line) > 0 {
			ss.running = false
			ss.settle()
			if !again && !s.closed && ss.state != StateDone {
				s.emit(ss, "brain.paused", ss.waitsFor(map[string]any{}))
			}
			// Saved now: else a restart takes the turn for a cut one.
			s.markDirty(ss)
			s.active--
			if again {
				s.wait(ss)
			} else {
				s.fill()
			}
			if s.active == 0 {
				close(s.idle)
				s.idle = nil
			}
			s.mu.Unlock()
			s.wakeRun()
			return
		}
		wakes := append(ss.unseen, ss.queue...)
		ss.unseen, ss.queue = nil, nil
		ss.inflight, ss.starting = slices.Clone(wakes), ss.conv == nil
		ss.state = StateActive
		s.markDirty(ss) // a killed wisp is to find the turn, not an older state
		asked := ss.question
		if asked != nil {
			asked.ByPlace = byPlace
		}
		for i, w := range wakes {
			if w.Origin == OriginFront && !w.taken {
				// Owed again: a note of the turn before may have cleared
				// it while this message waited.
				ss.owed = true
				w.ReplyTo = ss.repliesTo(w, asked)
				wakes[i].ReplyTo = w.ReplyTo
				wakes[i].aside = ss.question.missed(w)
				wakes[i].refused = s.hear(ss, w)
				wakes[i].elsewhere = ss.repliesElsewhere(w, asked)
			}
			if p, ok := w.Data["permission"].(string); ok && w.Origin == OriginWorker {
				ss.told(w.Ref, p)
			}
		}
		if asked != nil && ss.question == asked {
			s.remind(ss, wakes)
		}
		// The words set aside come again with the turn that closes the question,
		// or that tells of its expiry: the session needs them to decide, and no
		// request the question names can be allowed before. With every turn, an
		// old order among them would be done again.
		var aside []Wake
		for _, w := range wakes {
			aside = append(aside, w.expired...)
		}
		if asked != nil && ss.question != asked {
			aside = append(aside, asked.givenAgain()...)
		}
		var earlier []Wake
		for _, a := range aside {
			same := func(w Wake) bool { return w.ID == a.ID }
			if i := slices.IndexFunc(wakes, same); i >= 0 {
				wakes[i].aside = true // here already, and still to be explained
			} else if !slices.ContainsFunc(earlier, same) {
				earlier = append(earlier, a)
			}
		}
		wakes = append(earlier, wakes...)
		ss.turnOwes = ss.owed
		ss.rescuing = slices.ContainsFunc(wakes, func(w Wake) bool { return w.Origin == OriginRescue })
		text := s.envelope(ss, wakes)
		s.mu.Unlock()
		s.flush(ss) // a reminder doesn't wait for the turn
		s.turn(ss, wakes, text)
		s.mu.Lock()
		reason := ss.rescue // cleared once its wake is queued, so saved till then
		s.mu.Unlock()
		if reason != "" {
			s.rescueWake(ss, reason)
		}
	}
}

// waitsFor adds what wakes a resting session, besides a message, to the data of
// an item, in a fixed order; nothing when nothing does. s.mu is held.
func (ss *session) waitsFor(data map[string]any) map[string]any {
	var out []string
	for _, w := range []struct {
		name string
		is   bool
	}{
		{"worker", len(ss.workers) > 0},
		{"answer", ss.question != nil},
		{"timer", len(ss.timers) > 0},
		{"event", len(ss.subs)+len(ss.watches) > 0},
		{"retry", !ss.retryAt.IsZero()},
	} {
		if w.is {
			out = append(out, w.name)
		}
	}
	if len(out) > 0 {
		data["waits_for"] = out
	}
	return data
}

// settle gives a session whose turn is over the state it rests in. s.mu is
// held.
func (ss *session) settle() {
	switch {
	case ss.state == StateFailed:
	case ss.finished:
		ss.state = StateDone
	case ss.question != nil:
		ss.state = StateWaiting
	default:
		ss.state = StateIdle
	}
}

func (s *Supervisor) turn(ss *session, wakes []Wake, text string) {
	ids := make([]string, len(wakes))
	for i, w := range wakes {
		ids[i] = w.ID
	}
	ctx, cancel := context.WithTimeout(s.ctx, s.cfg.TurnTimeout)
	defer cancel()
	s.mu.Lock()
	conv, resume := ss.conv, ss.claudeID
	ss.inflight = slices.Clone(wakes)
	ss.span = trace.NewID(s.now())
	turnID := ss.span
	notes, retryAt := ss.notes, ss.retryAt
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		ss.span = ""
		if !ss.interrupted {
			ss.inflight = nil
		}
		s.mu.Unlock()
		s.flush(ss)
	}()
	var startDur time.Duration
	if conv == nil {
		spec := StartSpec{Thread: ss.thread, Model: s.cfg.Model, Prompt: s.prompt, Resume: resume, Skills: s.cfg.Skills,
			Servers: map[string]*mcp.Server{"brain": s.server(ss)}, Compacting: func() { s.compacting(ss) }}
		if s.cfg.Tools != nil {
			for k, v := range s.cfg.Tools(ss.thread) {
				if k != "brain" {
					spec.Servers[k] = v
				}
			}
		}
		t0 := time.Now()
		c, err := s.cfg.Engine.Start(ctx, spec)
		startDur = time.Since(t0)
		if err != nil {
			s.startFailed(ss, wakes, ids, fmt.Errorf("start: %w", err))
			return
		}
		conv = c
		s.mu.Lock()
		ss.conv, ss.starting = conv, false
		ss.retryAt = time.Time{}
		s.markDirty(ss)
		if a, ok := c.(Afresher); ok && a.Afresh() {
			s.emit(ss, "brain.problem", map[string]any{"error": "the conversation to resume is gone, started a new one", "lost": resume})
			ss.claudeID, resume = "", ""
		}
		fresh := ss.claudeID == ""
		lost := fresh && ss.turns > 0
		if lost {
			// This model never read the operator's words. The envelope is
			// written again: it lists the requests to ask about.
			ss.takeBack()
			text = s.envelope(ss, wakes)
		}
		s.mu.Unlock()
		if fresh {
			ss.memRev = "" // a new conversation has not seen the memory block
		}
		text = s.withMemory(ss, text)
		if lost {
			text = lostConversation + text
		}
	} else {
		text = s.withMemory(ss, text)
	}
	if len(expired(wakes)) > 0 {
		// The operator was promised the default, or word of what is dropped. Only
		// now: a start that fails is retried, and has its own note.
		s.mu.Lock()
		ss.owed, ss.turnOwes, ss.informed = true, true, false
		s.mu.Unlock()
	}
	// The item says that the session has these wakes, and nothing gives them again
	// after a restart: so the session is safe first.
	s.saveNow(ss)
	if s.ctx.Err() != nil {
		// Close came first and may have cut the save. No model has the wakes and
		// no item says so: the last save keeps them for the next start, and
		// should it fail, whoever gave them can give them again.
		s.mu.Lock()
		ss.interrupted, ss.starting = true, true
		ss.endProcess()
		s.mu.Unlock()
		_ = conv.Close()
		return
	}
	s.cfg.Sink.Emit(trace.Item{ID: turnID, TS: s.now(), Trace: s.cfg.Operator, Span: turnID, CausedBy: ids, Thread: ss.thread,
		Actor: trace.Actor{Kind: trace.ActorBrain, Model: ss.model, Session: resume}, Type: "brain.turn",
		Data: map[string]any{"wakes": ids, "envelope": text, "resumed": resume != "" && startDur > 0}})
	res, err := conv.Turn(ctx, text, func(tc ToolCall) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.emit(ss, "brain.tool_call", tc)
	})
	res.Start = startDur
	s.mu.Lock()
	ss.turns++
	ss.costUSD += res.CostUSD
	if res.SessionID != "" {
		ss.claudeID = res.SessionID
	}
	if res.Model != "" {
		ss.model = res.Model
	}
	s.mu.Unlock()
	for _, th := range res.Thinking {
		s.emit(ss, "brain.thinking", map[string]any{"text": th})
	}
	for _, tc := range res.Tools {
		if tc.Unfinished { // the others are written
			s.emit(ss, "brain.tool_call", tc)
		}
	}
	s.emit(ss, "brain.turn_end", map[string]any{"result": res, "error": errText(err)})
	if len(res.MCP) > 0 && startDur > 0 { // reported once per process
		s.emit(ss, "brain.problem", map[string]any{"error": "MCP servers did not connect", "mcp": res.MCP})
	}
	s.mu.Lock()
	if ss.span == "" { // Close ended the turn: it outlived the wait
		ss.conv = nil
		s.mu.Unlock()
		s.flush(ss)
		_ = conv.Close()
		return
	}
	if err != nil {
		ss.lastErr = err.Error()
		ss.endProcess()
		// Decided before the close, as after a turn that ended well: a turn
		// that fails as wisp stops is cut and given again, unless it finished
		// and owes no answer; any other failed by itself and has its rescue
		// saved.
		ss.interrupted = s.closed && s.unfinished(ss)
		cause, _ := claudefail.Of(err)
		s.emit(ss, "brain.problem", map[string]any{"error": err.Error(), "cause": string(cause)})
		if !ss.interrupted {
			finished, owes := ss.finished, ss.turnOwes
			if ss.finished { // it called finish before it failed
				s.endSession(ss)
				s.dropAsked(ss)
			}
			if !s.closed {
				why := "failed: " + err.Error()
				if gone := expired(wakes); len(gone) > 0 {
					why += ". It was to act on this: " + strings.Join(gone, " ")
				}
				s.needsRescue(ss, why, err)
				if ss.rescue != "" && ss.finished {
					ss.reopen() // a restart is to give the rescue
				}
			}
			// The operator's words go with the rescue, unless the job was
			// finished: that must not be done twice.
			if words := operators(wakes); ss.rescue != "" && !finished {
				for i := range words {
					words[i].Heard, words[i].taken = true, true // not to count as an answer now
				}
				ss.unseen = append(words, ss.unseen...)
			}
			if !finished && !owes && !s.closed && ss.notes == notes {
				s.retryTurn(ss, wakes, retryAt, err)
			}
			ss.span, ss.inflight = "", nil
			ss.settle()
		}
		if !ss.interrupted {
			s.turnFailed(ss)
		}
		s.markDirty(ss)
		s.mu.Unlock()
		s.flush(ss)
		_ = conv.Close()
		return
	}
	ss.interrupted, ss.tries = false, 0
	// A session that ends a turn with nothing to wait for can only be woken
	// by a message on its thread, which reopens it: so it is done, even if
	// it did not call finish.
	if !ss.finished && len(ss.queue) == 0 && ss.question == nil && len(ss.subs) == 0 && len(ss.watches) == 0 && len(ss.timers) == 0 && len(ss.workers) == 0 {
		// The operator asked and heard nothing: rescued, not done yet.
		s.needsRescue(ss, "ended without telling the operator anything, with nothing left to wait for", nil)
		if ss.rescue == "" {
			ss.finished, ss.autoFinished = true, true
		}
	}
	// With their newer words waiting, the process that got a yes reads them
	// and decides: it is the only one that may.
	closeIt := ss.finished || !s.cfg.KeepWarm && !s.deciding(ss)
	if ss.finished {
		s.endSession(ss)
		s.dropAsked(ss)
	}
	if closeIt {
		ss.endProcess()
	}
	// The turn is over, however long its process takes to close: a shutdown
	// meanwhile must not save it as cut, to be run again.
	ss.span, ss.inflight = "", nil
	ss.settle()
	s.markDirty(ss)
	s.mu.Unlock()
	s.flush(ss)
	if closeIt {
		_ = conv.Close()
	}
}

// compacting takes every yes back before a session's conversation is
// compacted: the words that could take one back may not survive it.
func (s *Supervisor) compacting(ss *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss.takeBack()
}

// lostConversation goes before the envelope of a session that ran before and
// has no conversation to resume.
const lostConversation = "<notice>The earlier conversation of this session is gone. Check what was already done before you repeat it.</notice>\n"

// flush hands the session's outbox to OnNote, outside the lock.
func (s *Supervisor) flush(ss *session) {
	s.mu.Lock()
	notes := ss.outbox
	ss.outbox = nil
	s.mu.Unlock()
	if s.cfg.OnNote == nil || len(notes) == 0 {
		return
	}
	s.cfg.OnNote(notes...)
}

// endSession drops what a finished session holds. s.mu is held.
func (s *Supervisor) endSession(ss *session) {
	s.drop(ss)
	end := map[string]any{"summary": ss.summary, "auto": ss.autoFinished, "turns": ss.turns, "cost_usd": ss.costUSD}
	if ss.outcome != "" {
		end["outcome"] = ss.outcome
	}
	s.emit(ss, "brain.end", end)
}

// drop ends every hold and the open question. s.mu is held.
func (s *Supervisor) drop(ss *session) {
	for _, x := range ss.subs {
		s.emit(ss, "brain.hold", map[string]any{"event": "dropped", "kind": HoldSub, "hold": x})
	}
	for _, x := range ss.watches {
		s.emit(ss, "brain.hold", map[string]any{"event": "dropped", "kind": HoldWatch, "hold": x})
	}
	for _, x := range ss.timers {
		s.emit(ss, "brain.hold", map[string]any{"event": "dropped", "kind": HoldTimer, "hold": x})
	}
	ss.tries, ss.retryAt = 0, time.Time{}
	if q := ss.question; q != nil {
		s.unanswered(ss, q)
		ss.closed, ss.closedAt = q, s.now()
		s.emit(ss, "brain.ask_end", map[string]any{"outcome": "dropped", "question": q.Text, "note": q.Note})
	}
	ss.subs, ss.watches, ss.timers, ss.question = nil, nil, nil, nil
	s.stopWorkers(ss)
}

// unfinished says the turn that wisp's stop cuts has to be given again: it did
// not call finish, or the operator's words still have no answer, and then its
// finish is undone. s.mu is held.
func (s *Supervisor) unfinished(ss *session) bool {
	if ss.finished && !ss.turnOwes {
		return false
	}
	if ss.finished {
		ss.reopen()
	}
	return true
}

// DroppedEnded is the why of a brain.dropped item for wakes that came too late
// for a session that had ended.
const DroppedEnded = "the session had ended"

// Why wakes get no turn (brain.dropped).
const (
	sessionEnded = DroppedEnded
	toldNotDone  = "the operator was told that the job stopped"
	tooMany      = "too many waited for a start"
	newerRun     = "a newer run of the routine took its place"
)

// dropped records wakes that get no turn, and why. A restart goes by it: what
// it names isn't given again (live.Manager.GiveTask). s.mu is held.
func (s *Supervisor) dropped(ss *session, wakes []Wake, why string) {
	if len(wakes) == 0 {
		return
	}
	ids := make([]string, len(wakes))
	for i, w := range wakes {
		ids[i] = w.ID
	}
	s.emit(ss, "brain.dropped", map[string]any{"wakes": ids, "why": why})
}

// dropAsked drops what waits for a session that finished in this turn and that
// it asked for itself (a timer, an event, a worker's report). A message of the
// Front or the API and a question's expiry, whose default the operator was
// promised, are kept, and reopen the session. s.mu is held.
func (s *Supervisor) dropAsked(ss *session) {
	var gone []Wake
	ss.queue = slices.DeleteFunc(ss.queue, func(w Wake) bool {
		if isMessage(w) || w.tellsExpiry() {
			return false
		}
		gone = append(gone, w)
		return true
	})
	s.dropped(ss, gone, sessionEnded)
	if len(ss.queue) > 0 {
		ss.reopen()
	}
}

// isMessage says w was sent to the session: by the Front or through the API.
func isMessage(w Wake) bool { return w.Origin == OriginFront || w.Origin == OriginAPI }

// reopen makes a finished or failed session an idle one.
func (ss *session) reopen() {
	ss.state, ss.finished, ss.autoFinished = StateIdle, false, false
	ss.summary, ss.outcome = "", ""
}

// maxUnseen bounds the wakes kept from turns that failed to start, the Front's
// not counted: they carry the operator's words, which are never dropped without
// telling them.
const maxUnseen = 20

// startFailed handles a turn whose process did not start: like a failed
// turn, the session keeps what it holds and is rescued once. The wakes are
// kept for the next turn, as no model saw them; the ones nobody is told
// about are tried again (retry.go).
func (s *Supervisor) startFailed(ss *session, wakes []Wake, caused []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss.lastErr = err.Error()
	if s.closed {
		// Saved as inflight, given again after a restart. It stays marked as
		// starting: no model had these wakes.
		ss.interrupted = true
		return
	}
	ss.starting = false
	for _, w := range wakes {
		// A rescue's advice is about one failure.
		if w.Origin == OriginRescue {
			continue
		}
		w.taken = true
		ss.unseen = append(ss.unseen, w)
	}
	s.leaveOut(ss)
	cause, _ := claudefail.Of(err)
	s.emit(ss, "brain.problem", map[string]any{"error": err.Error(), "cause": string(cause)}, caused...)
	owed := ss.owed
	s.needsRescue(ss, "failed: "+err.Error(), err)
	if ss.rescue != "" {
		s.turnFailed(ss)
		return
	}
	defer s.turnFailed(ss)
	if owed {
		// The operator was told it didn't get done: a restart must not run
		// their words behind their back. They can ask again.
		ss.lose(ss.unseen)
		var told []Wake
		ss.unseen = slices.DeleteFunc(ss.unseen, func(w Wake) bool {
			if w.Origin != OriginFront {
				return false
			}
			told = append(told, w)
			return true
		})
		s.dropped(ss, told, toldNotDone)
	}
	s.retryLater(ss, err)
}

// turnFailed records that a turn, or its start, has failed and been seen to:
// retry says that the session is tried again at once. s.mu is held.
func (s *Supervisor) turnFailed(ss *session) {
	s.emit(ss, "brain.turn_failed", map[string]any{"retry": ss.rescue != ""})
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// SessionView is a session as a UI or a test sees it.
type SessionView struct {
	Thread   string    `json:"thread"`
	Purpose  string    `json:"purpose"`
	Origin   string    `json:"origin"`
	Routine  string    `json:"routine,omitempty"`
	Started  time.Time `json:"started"`
	State    string    `json:"state"`
	Subs     []Sub     `json:"subs,omitempty"`
	Watches  []Watch   `json:"watches,omitempty"`
	Timers   []Timer   `json:"timers,omitempty"`
	Question *Question `json:"question,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	Turns    int       `json:"turns"`
	Notes    int       `json:"notes"`
	CostUSD  float64   `json:"cost_usd"`
	ClaudeID string    `json:"claude_id,omitempty"`
	Error    string    `json:"error,omitempty"`
	// Workers are the session's live workers.
	Workers []string `json:"workers,omitempty"`
	// Interrupted says shutting down cut the session's last turn.
	Interrupted bool `json:"interrupted,omitempty"`
	// Pending are the wakes a restart gives the session again: the cut
	// turn's, then the queued ones.
	Pending []Wake `json:"pending,omitempty"`
	// Retries counts the retries of a failed start so far, RetryAt is when
	// the next one is due.
	Retries int       `json:"retries,omitempty"`
	RetryAt time.Time `json:"retry_at,omitzero"`
	// Owed says the operator waits for an answer no note gave yet: a job that
	// ends without one is rescued, or they are told, after a restart too.
	Owed bool `json:"owed,omitempty"`
	// GivenUp is when the operator was shown the last question that was closed
	// without an answer, while they wrote nothing after it: their next words
	// may answer it, so they allow no permission.
	GivenUp time.Time `json:"given_up_at,omitzero"`
	// RanOut is the last question that was closed without an answer, and
	// RanOutAt when, while the operator wrote nothing after it to any job.
	RanOut   string    `json:"ran_out,omitempty"`
	RanOutAt time.Time `json:"ran_out_at,omitzero"`
	// Unshown are the notes of such questions the Front had not passed on: it
	// may still do so, and their next words may then answer one.
	Unshown []string `json:"unshown,omitempty"`
}

// Sessions returns every session, oldest first.
// Prompt returns the system prompt and model every brain session starts with.
func (s *Supervisor) Prompt() (prompt, model string) { return s.prompt, s.cfg.Model }

// RoutineView is a routine with its next run (a cron routine's).
type RoutineView struct {
	Routine
	Next *time.Time `json:"next,omitempty"`
}

// Routines returns the routines, with the next run of the cron ones.
func (s *Supervisor) Routines() []RoutineView {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RoutineView, 0, len(s.routines))
	for _, r := range s.routines {
		v := RoutineView{Routine: r.Routine}
		if !r.next.IsZero() {
			next := r.next
			v.Next = &next
		}
		out = append(out, v)
	}
	return out
}

func (s *Supervisor) Sessions() []SessionView {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SessionView, 0, len(s.order))
	for _, th := range s.order {
		out = append(out, s.view(s.sessions[th]))
	}
	return out
}

// view is ss as a SessionView. s.mu is held.
func (s *Supervisor) view(ss *session) SessionView {
	v := SessionView{Thread: ss.thread, Purpose: ss.purpose, Origin: ss.origin, Routine: ss.routine,
		Started: ss.started, State: ss.state, Subs: slices.Clone(ss.subs), Watches: slices.Clone(ss.watches),
		Timers: slices.Clone(ss.timers), Summary: ss.summary, Turns: ss.turns, Notes: ss.notes, CostUSD: ss.costUSD,
		ClaudeID: ss.claudeID, Error: ss.lastErr, Workers: slices.Sorted(maps.Keys(ss.workers)), Interrupted: ss.interrupted}
	if ss.interrupted || ss.starting {
		v.Pending = slices.Clone(ss.inflight)
	}
	if !ss.starting { // a turn had them: cut, they are given as such
		for i := range v.Pending {
			v.Pending[i].Heard = true
		}
	}
	v.Retries, v.RetryAt, v.Owed, v.GivenUp = ss.tries, ss.retryAt, ss.owed, ss.givenUp
	v.Unshown = slices.Clone(ss.unshown)
	if ss.ranOut.since.ID == "" {
		v.RanOut, v.RanOutAt = ss.ranOut.text, ss.ranOut.at
	}
	v.Pending = append(append(v.Pending, ss.unseen...), ss.queue...)
	v.Pending = slices.DeleteFunc(v.Pending, func(w Wake) bool { return w.past })
	if ss.rescue != "" {
		// Not queued yet: a restart is to rescue it all the same.
		v.Pending = append(v.Pending, Wake{ID: ss.rescueID, Origin: OriginRescue, Thread: ss.thread, Text: ss.rescueText(ss.rescue) + "\n\n" + rescueAsk + ss.givenAgain()})
	}
	if len(v.Workers) == 0 && len(ss.stopped) > 0 {
		v.Workers = slices.Clone(ss.stopped)
	}
	if ss.question != nil {
		q := *ss.question
		v.Question = &q
	}
	return v
}
