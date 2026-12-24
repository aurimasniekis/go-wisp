package iosapp

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Progress (docs/ios-app.md, "Progress"): what the assistant is doing about the
// oldest unanswered message of the app, or about a job asked there. It is kept
// in memory, at most one per operator (milestone 1 has one chat), and worked
// out from the log, what the dispatcher says and the assistants' items. The
// event streams read it; nothing on the assistant's way waits for them.

// The states of a progress, and the outcomes of one that ended without a row.
const (
	ProgressWaiting      = "waiting"
	ProgressTranscribing = "transcribing"
	ProgressThinking     = "thinking"
	ProgressHandedOver   = "handed_over"
	ProgressWorking      = "working"
	ProgressNoteReceived = "note_received"
	ProgressEnded        = "ended"

	OutcomeNoMessage = "no_message"
	OutcomeFailed    = "failed"
	OutcomeReplaced  = "replaced"
	OutcomeDelayed   = "delayed"
)

const (
	// holdLimit is how long one progress can say to hold the next message.
	holdLimit = 5 * time.Minute
	// noteLimit and jobLimit end what nothing else does: a note that no Front
	// turn put into words, and a job of which nothing more is heard. A brain
	// turn says nothing while a tool runs, so jobLimit gives way to twice
	// turn_timeout when that is longer.
	noteLimit = 30 * time.Minute
	jobLimit  = 2 * time.Hour
	// endedKept is how many ended progresses a stream can still look up.
	endedKept = 64
)

// Progress is one progress as it is now.
type Progress struct {
	Chat    int64
	ID      string
	Message int64 // the operator's row that caused it; 0: not known
	Holds   bool
	State   string
	Since   time.Time
	Outcome string // with State ProgressEnded
}

// ProgressView is an operator's progress for a stream.
type ProgressView struct {
	Open *Progress // nil: none
	// Ending says that a row that ends the open one is being stored: nothing is
	// to be said about progress until that is over.
	Ending bool
	// Ended are the last ones that ended. An outcome of "" says that a row
	// ended it, which names it.
	Ended []Progress
}

// Progress returns the operator's progress, and a channel that is closed at its
// next change. It writes and waits for nothing.
func (g *Gateway) Progress(operator string) (ProgressView, <-chan struct{}) {
	return g.dispatcher(operator).p.view(g.cfg.HoldLimit)
}

// progress keeps one operator's. Nothing is read or written while mu or qmu is
// held, so whoever holds them is soon done.
type progress struct {
	o *dispatcher

	// What the items tap leaves for later: it never waits for anything.
	qmu    sync.Mutex
	queued [][]trace.Item
	kick   chan struct{}

	mu   sync.Mutex
	jobs map[string]*job // by thread
	seq  int             // orders the changes of the jobs
	// there says that the dispatcher found an assistant for the messages, and
	// thinking names the message whose Front turn has begun.
	there    bool
	thinking string
	open     *slot
	ended    []Progress
	// gen counts what was stored, so that a look made before it isn't gone by.
	gen    int
	change chan struct{}
}

// job is what is known of a brain job that goes on.
type job struct {
	// waiting are the wakes that wait for a turn, and notes the notes on their
	// way to a row of the app, with when each came.
	waiting map[string]bool
	notes   map[string]time.Time
	// coming counts, by note, the deliveries to the app that a Front turn made
	// for it and that aren't through.
	coming  map[string]int
	running bool
	touched time.Time
	changed int
	// outcome is how its progress ends once nothing is left of it.
	outcome string
	// home is where it was asked, once looked up: nil when it was not in the app.
	looked bool
	home   *applog.Job
}

func (j *job) state() string {
	switch {
	case len(j.notes) > 0:
		return ProgressNoteReceived
	case j.running:
		return ProgressWorking
	case len(j.waiting) > 0:
		return ProgressHandedOver
	}
	return ""
}

// slot is the open progress: of a message (ref, group) or a job (thread).
type slot struct {
	Progress
	thread     string
	ref, group string
	untried    bool
	claimed    bool
}

func newProgress(o *dispatcher) *progress {
	return &progress{o: o, kick: make(chan struct{}, 1), jobs: map[string]*job{}, change: make(chan struct{})}
}

func (p *progress) wake() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// items takes what the assistants emit, to be read by the follower.
func (p *progress) items(items []trace.Item) {
	var keep []trace.Item
	for _, it := range items {
		switch it.Type {
		case "brain.wake", "brain.turn", "brain.turn_end", "brain.turn_failed", "brain.dropped", "brain.note", "brain.advice", "front.block", itemGuard:
			keep = append(keep, it)
		}
	}
	if len(keep) == 0 {
		return
	}
	p.qmu.Lock()
	p.queued = append(p.queued, keep)
	p.qmu.Unlock()
	p.wake()
}

// drain reads the items that wait. p.mu is held.
func (p *progress) drain() {
	p.qmu.Lock()
	queued := p.queued
	p.queued = nil
	p.qmu.Unlock()
	for _, batch := range queued {
		p.blocks(batch)
		for _, it := range batch {
			p.item(it)
		}
	}
}

// touch returns a job that something was heard of. p.mu is held.
func (p *progress) touch(thread string) *job {
	j := p.jobs[thread]
	if j == nil {
		j = &job{waiting: map[string]bool{}, notes: map[string]time.Time{}, coming: map[string]int{}}
		p.jobs[thread] = j
	}
	p.seq++
	j.changed, j.touched, j.outcome = p.seq, time.Now(), OutcomeNoMessage
	return j
}

// item reads one item of a job. p.mu is held.
func (p *progress) item(it trace.Item) {
	if it.Thread == "" {
		return
	}
	data, _ := it.Data.(map[string]any)
	switch it.Type {
	case "brain.wake":
		w, ok := it.Data.(brain.Wake)
		if !ok {
			return
		}
		j := p.touch(it.Thread)
		delete(j.waiting, retryWake)
		if again, ok := w.Data["again"].(string); ok {
			delete(j.waiting, again)
			j.running = false // the turn it was in was cut
		}
		j.waiting[w.ID] = true
	case "brain.turn":
		j := p.touch(it.Thread)
		ids, _ := data["wakes"].([]string)
		for _, id := range ids {
			delete(j.waiting, id)
		}
		delete(j.waiting, retryWake)
		j.running = true
	case "brain.turn_end":
		// A failed turn is over once the brain says whether it tries again.
		if e, _ := data["error"].(string); e == "" && p.jobs[it.Thread] != nil {
			p.touch(it.Thread).running = false
		}
	case "brain.turn_failed":
		j := p.touch(it.Thread)
		j.running = false
		if retry, _ := data["retry"].(bool); retry {
			j.waiting[retryWake] = true
		} else {
			clear(j.waiting)
			j.outcome = OutcomeFailed
		}
	case "brain.dropped":
		if p.jobs[it.Thread] == nil {
			return
		}
		j := p.touch(it.Thread)
		ids, _ := data["wakes"].([]string)
		for _, id := range ids {
			delete(j.waiting, id)
		}
		if why, _ := data["why"].(string); why != brain.DroppedEnded {
			j.outcome = OutcomeFailed
		}
	case "brain.note":
		// The brain's own, or the Front's record of one it was given.
		// That a job waits is no answer of it: its row ends no progress.
		id := ""
		if n, ok := it.Data.(front.Note); ok {
			if !n.Waiting {
				id = n.ID
			}
		} else if waiting, _ := data["waiting"].(bool); !waiting {
			id, _ = data["id"].(string)
		}
		if id != "" {
			p.touch(it.Thread).notes[id] = time.Now()
		}
	case "brain.advice":
		withdrawn, _ := data["withdrawn"].([]string)
		if j := p.jobs[it.Thread]; j != nil && len(withdrawn) > 0 {
			j = p.touch(it.Thread)
			for _, id := range withdrawn {
				delete(j.notes, id)
			}
		}
	}
}

// retryWake stands for the try that comes at once after a failed turn.
const retryWake = "retry"

// blocks reads what a Front turn said about notes: one that gets no row in the
// app is done with. p.mu is held.
func (p *progress) blocks(batch []trace.Item) {
	said := map[string]int{} // by note: the deliveries to the app it has
	for _, it := range batch {
		data, _ := it.Data.(map[string]any)
		re, _ := data["re"].(string)
		kind, _ := data["kind"].(string)
		target, _ := data["target"].(string)
		switch {
		case it.Type == itemBlock:
		case it.Type == itemGuard && data["rule"] == "files go in writing":
			// The files go out as a delivery of their own.
			after, _ := data["after"].(map[string]string)
			kind, target = after["kind"], after["target"]
		default:
			continue
		}
		if kind == front.KindTask {
			continue
		}
		n := said[re]
		if kind == front.KindSend && (target == front.SourceApp || target == front.SourceAppVoice) {
			n++
		}
		said[re] = n
	}
	for thread, j := range p.jobs {
		for note := range j.notes {
			switch n, ok := said[note]; {
			case !ok:
			case n == 0:
				delete(p.touch(thread).notes, note)
			default:
				j.coming[note] = n
			}
		}
	}
}

// phase notes how far the dispatcher is with a message: its Front turn has
// begun, or (with "") none has it.
func (p *progress) phase(ref string) {
	p.mu.Lock()
	p.thinking = ref
	p.mu.Unlock()
	p.wake()
}

// assistant notes whether there is one that takes the app's messages.
func (p *progress) assistant(there bool) {
	p.mu.Lock()
	changed := p.there != there
	p.there = there
	p.mu.Unlock()
	if changed {
		p.wake()
	}
}

// rehome has the homes of these jobs looked up again.
func (p *progress) rehome(threads []string) {
	p.mu.Lock()
	for _, t := range threads {
		if j := p.jobs[t]; j != nil {
			j.looked, j.home = false, nil
		}
	}
	p.gen++
	p.mu.Unlock()
	p.wake()
}

// claim takes the open progress for a row that is about to be stored, when it
// is of the message ref, or of the job that has the note: it returns its id, or
// "". settle says what came of the row.
func (p *progress) claim(ref, note string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drain()
	s := p.open
	if s == nil || s.claimed { // another row is ending it
		return ""
	}
	if s.thread == "" {
		if ref == "" || s.ref != ref {
			return ""
		}
	} else if j := p.jobs[s.thread]; note == "" || j == nil {
		return ""
	} else if _, ok := j.notes[note]; !ok {
		return ""
	}
	s.claimed = true
	p.notify()
	return s.ID
}

// settle ends a claim: with stored the row is there, and names the progress id.
// note is a note that has had its answer, if stored: rows of it are there.
func (p *progress) settle(id, note string, stored bool) {
	p.mu.Lock()
	p.gen++
	if p.open != nil && p.open.claimed && p.open.ID == id {
		if stored {
			p.end("")
		} else {
			p.open.claimed = false
		}
		p.notify()
	}
	if stored && note != "" {
		p.drain()
		for thread, j := range p.jobs {
			if _, ok := j.notes[note]; ok {
				delete(p.touch(thread).notes, note)
			}
		}
	}
	p.mu.Unlock()
	p.wake()
}

// rowless notes that a delivery of note is through and made no row. The note is
// done with once none of its deliveries is still to come: a later one may make
// the row that ends the progress.
func (p *progress) rowless(note string) {
	p.mu.Lock()
	p.gen++
	p.drain()
	for thread, j := range p.jobs {
		if _, ok := j.notes[note]; !ok {
			continue
		}
		if j.coming[note]--; j.coming[note] <= 0 {
			delete(j.coming, note)
			delete(p.touch(thread).notes, note)
		}
	}
	p.mu.Unlock()
	p.wake()
}

// end closes the open progress. p.mu is held.
func (p *progress) end(outcome string) {
	e := p.open.Progress
	e.State, e.Holds, e.Outcome = ProgressEnded, false, outcome
	p.ended = append(p.ended, e)
	if len(p.ended) > endedKept {
		p.ended = slices.Delete(p.ended, 0, len(p.ended)-endedKept)
	}
	p.open = nil
}

// notify tells the streams of a change. p.mu is held.
func (p *progress) notify() {
	close(p.change)
	p.change = make(chan struct{})
}

func (p *progress) view(hold time.Duration) (ProgressView, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := ProgressView{Ended: slices.Clone(p.ended)}
	if s := p.open; s != nil {
		if s.claimed {
			v.Ending = true
		} else {
			now := s.Progress
			now.Holds = s.thread == "" && now.State != ProgressWaiting && time.Since(now.Since) < hold
			v.Open = &now
		}
	}
	return v, p.change
}

// look is what was read for one reconciling.
type look struct {
	row      *applog.Row // the oldest open message of the app
	answered bool
	jobs     bool // there is an assistant for the jobs' answers
	// silent is how long a job of which nothing is heard is shown.
	silent time.Duration
}

// follow keeps the progress up to date, until a stop.
func (p *progress) follow() {
	o := p.o
	for o.g.ctx.Err() == nil {
		changed := o.g.cfg.App.Changed(o.operator) // before the look, so that nothing falls in between
		again, err := p.reconcile(o.g.ctx)
		if err != nil && o.g.ctx.Err() == nil {
			o.g.log.Warn("iosapp: progress", "operator", o.operator, "err", err)
		}
		// What no change tells of: a removed assistant, and the limits.
		var timer <-chan time.Time
		if again {
			timer = time.After(o.g.cfg.Poll)
		}
		select {
		case <-o.g.ctx.Done():
		case <-changed:
		case <-p.kick:
		case <-timer:
		}
	}
}

// reconcile reads what there is to read and opens, changes or ends the
// progress. It says whether to look again after a while without a change.
func (p *progress) reconcile(ctx context.Context) (bool, error) {
	o := p.o
	p.mu.Lock()
	p.drain()
	gen := p.gen
	var unknown []string
	for thread, j := range p.jobs {
		if !j.looked {
			unknown = append(unknown, thread)
		}
	}
	p.mu.Unlock()

	var l look
	row, _, err := o.g.cfg.App.Open(ctx, o.operator)
	switch {
	case errors.Is(err, applog.ErrNoRow):
	case err != nil:
		return true, err
	default:
		l.row = &row
		if l.answered, err = o.g.cfg.App.Answered(ctx, o.operator, row.Ref); err != nil {
			return true, err
		}
	}
	homes := map[string]*applog.Job{}
	for _, thread := range unknown {
		j, err := o.g.cfg.App.Job(ctx, o.operator, thread)
		switch {
		case errors.Is(err, applog.ErrNoRow):
			homes[thread] = nil
		case err != nil:
			return true, err
		default:
			homes[thread] = &j
		}
	}
	p.mu.Lock()
	some, silent := len(p.jobs) > 0, false
	for _, j := range p.jobs {
		silent = silent || time.Since(j.touched) >= o.g.cfg.JobLimit
	}
	p.mu.Unlock()
	// turn_timeout is asked for only once a job may have to end: it can wait
	// for a setup change. Without it no job ends for its silence this time.
	l.silent = math.MaxInt64
	if silent {
		l.silent = max(o.g.cfg.JobLimit, 2*o.a.TurnTimeout(o.operator))
	}
	if l.row == nil && some && o.a.Has(o.operator) { // it may wait for a setup change
		src, ok := o.a.Source(o.operator, front.SourceApp)
		l.jobs = ok && src.Channel == front.ChannelApp
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gen != gen {
		p.wake()
		return true, nil
	}
	for thread, home := range homes {
		if j := p.jobs[thread]; j != nil {
			j.looked, j.home = true, home
		}
	}
	p.expire(l.silent)
	if p.open == nil || !p.open.claimed {
		p.set(l)
	}
	for thread, j := range p.jobs {
		if j.state() == "" && (p.open == nil || p.open.thread != thread) {
			delete(p.jobs, thread)
		}
	}
	return p.open != nil || len(p.jobs) > 0, nil
}

// expire drops what nothing else ended. p.mu is held.
func (p *progress) expire(silent time.Duration) {
	noted := p.o.g.cfg.NoteLimit
	for thread, j := range p.jobs {
		for note, at := range j.notes {
			if time.Since(at) >= noted {
				delete(p.touch(thread).notes, note)
				j.outcome = OutcomeFailed
			}
		}
		if j.state() != "" && time.Since(j.touched) >= silent {
			clear(j.waiting)
			clear(j.notes)
			j.running, j.outcome = false, OutcomeFailed
		}
	}
}

// set makes the open progress what l and the jobs say. p.mu is held, and drain
// may have run since l was read: that only concerns jobs.
func (p *progress) set(l look) {
	var want *slot
	switch {
	case l.row != nil:
		want = p.message(l)
	case l.jobs:
		want = p.latest()
	}
	old := p.open
	if old != nil && want != nil && old.same(want) {
		changed := old.State != want.State || old.Message != want.Message
		old.State, old.Message, old.ref, old.group, old.untried = want.State, want.Message, want.ref, want.group, want.untried
		if changed {
			p.notify()
		}
		return
	}
	if old == nil && want == nil {
		return
	}
	if old != nil {
		p.end(p.why(old, l))
	}
	if want != nil {
		now := time.Now()
		want.ID, want.Since = "p-"+strings.ToLower(trace.NewID(now)), now
		p.open = want
	}
	p.notify()
}

// same says that two slots are one progress: of the same job, or of the same
// message, also when a row of its group arrived that has a lower id. That row
// may have been given already when it is first looked at.
func (s *slot) same(o *slot) bool {
	if s.thread != "" || o.thread != "" {
		return s.thread == o.thread
	}
	return s.ref == o.ref || s.group != "" && s.group == o.group && s.untried
}

// message is the progress of the oldest open message, if it has one.
func (p *progress) message(l look) *slot {
	r := l.row
	s := &slot{Progress: Progress{Chat: r.Chat, Message: r.ID, State: ProgressWaiting}, ref: r.Ref, group: r.Group.Key, untried: r.Tries == 0}
	switch {
	case !p.there || l.answered:
		return nil
	case r.Transcript == applog.TranscriptFailed:
		// Its line comes at once. One that was open stays for it to end.
		if p.open == nil || !p.open.same(s) {
			return nil
		}
		s.State = p.open.State
	case r.Transcript == applog.TranscriptPending:
		s.State = ProgressTranscribing
	case r.Ref == p.thinking:
		s.State = ProgressThinking
	}
	return s
}

// latest is the progress of the job that changed last.
func (p *progress) latest() *slot {
	var best *job
	var thread string
	for t, j := range p.jobs {
		if j.home != nil && j.state() != "" && (best == nil || j.changed > best.changed) {
			best, thread = j, t
		}
	}
	if best == nil {
		return nil
	}
	return &slot{Progress: Progress{Chat: best.home.Chat, Message: best.home.Row, State: best.state()}, thread: thread}
}

// why is the outcome of a progress that ends without a row.
func (p *progress) why(old *slot, l look) string {
	if old.thread == "" {
		if !p.there {
			return OutcomeDelayed
		}
		return OutcomeNoMessage
	}
	j := p.jobs[old.thread]
	switch {
	case l.row != nil: // a message of the operator took its place
		return OutcomeReplaced
	case !l.jobs:
		return OutcomeFailed
	case j == nil:
		return OutcomeNoMessage
	case j.state() == "":
		return j.outcome
	}
	return OutcomeReplaced // another job, or it was moved elsewhere
}
