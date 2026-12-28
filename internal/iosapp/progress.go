package iosapp

import (
	"context"
	"errors"
	"maps"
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
// oldest unanswered message of each of the app's chats, or about a job asked
// there. It is kept in memory, at most one per chat, and worked out from the log, what the dispatcher says and the assistants' items. The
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
	Topic   int64 // the topic it is of, when that is known
	ID      string
	Message int64 // the operator's row that caused it; 0: not known
	Holds   bool
	State   string
	Since   time.Time
	Outcome string // with State ProgressEnded
}

// ProgressView is an operator's progress for a stream.
type ProgressView struct {
	Open []Progress // by chat, at most one of each
	// Ending are the chats with one that a row ends which is being stored: nothing
	// is to be said about their progress until that is over.
	Ending []int64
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
	open     map[int64]*slot // by chat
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
	// home is where it was asked, as last looked up: nil when it was not in the
	// app. topic is its topic.
	home  *applog.Job
	topic int64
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
	return &progress{o: o, kick: make(chan struct{}, 1), jobs: map[string]*job{}, open: map[int64]*slot{}, change: make(chan struct{})}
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
			j.home = nil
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
	for _, s := range p.open {
		if s.claimed { // another row is ending it
			continue
		}
		if s.thread == "" {
			if ref == "" || s.ref != ref {
				continue
			}
		} else if j := p.jobs[s.thread]; note == "" || j == nil {
			continue
		} else if _, ok := j.notes[note]; !ok {
			continue
		}
		s.claimed = true
		p.notify()
		return s.ID
	}
	return ""
}

// settle ends a claim: with stored the row is there, and names the progress id.
// note is a note that has had its answer, if stored: rows of it are there.
func (p *progress) settle(id, note string, stored bool) {
	p.mu.Lock()
	p.gen++
	for chat, s := range p.open {
		if !s.claimed || s.ID != id {
			continue
		}
		if stored {
			p.end(chat, "")
		} else {
			s.claimed = false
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

// end closes a chat's open progress. p.mu is held.
func (p *progress) end(chat int64, outcome string) {
	e := p.open[chat].Progress
	e.State, e.Holds, e.Outcome = ProgressEnded, false, outcome
	p.ended = append(p.ended, e)
	if len(p.ended) > endedKept {
		p.ended = slices.Delete(p.ended, 0, len(p.ended)-endedKept)
	}
	delete(p.open, chat)
}

// notify tells the streams of a change. p.mu is held.
func (p *progress) notify() {
	close(p.change)
	p.change = make(chan struct{})
}

// noted says whether a note of one of these jobs is on its way to the app.
func (p *progress) noted(threads []string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drain()
	return slices.ContainsFunc(threads, func(t string) bool { return p.jobs[t] != nil && len(p.jobs[t].notes) > 0 })
}

func (p *progress) view(hold time.Duration) (ProgressView, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := ProgressView{Ended: slices.Clone(p.ended)}
	for _, chat := range slices.Sorted(maps.Keys(p.open)) {
		s := p.open[chat]
		if s.claimed {
			v.Ending = append(v.Ending, chat)
			continue
		}
		now := s.Progress
		now.Holds = s.thread == "" && now.State != ProgressWaiting && time.Since(now.Since) < hold
		v.Open = append(v.Open, now)
	}
	return v, p.change
}

// look is what was read for one reconciling.
type look struct {
	rows map[int64]openRow // by chat: its oldest open message
	jobs bool              // there is an assistant for the jobs' answers
	// silent is how long a job of which nothing is heard is shown.
	silent time.Duration
}

type openRow struct {
	applog.Row
	answered bool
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
	threads := slices.Collect(maps.Keys(p.jobs))
	p.mu.Unlock()

	l := look{rows: map[int64]openRow{}}
	open, err := o.g.cfg.App.Open(ctx, o.operator)
	if err != nil {
		return true, err
	}
	for _, r := range open {
		answered, err := o.g.cfg.App.Answered(ctx, o.operator, r.Ref)
		if err != nil {
			return true, err
		}
		l.rows[r.Chat] = openRow{r.Row, answered}
	}
	// Each time: a job's topic can come and go while it works.
	type place struct {
		home  *applog.Job
		topic int64
	}
	homes, some := map[string]place{}, false
	for _, thread := range threads {
		j, err := o.g.cfg.App.Job(ctx, o.operator, thread)
		if errors.Is(err, applog.ErrNoRow) {
			homes[thread] = place{}
			continue
		}
		if err != nil {
			return true, err
		}
		at := place{&j, 0}
		if j.Chat != applog.QuickChat {
			at.topic = j.Chat
		} else if j.Talk != 0 {
			if at.topic, err = o.g.cfg.App.TopicOf(ctx, o.operator, j.Talk); err != nil {
				return true, err
			}
		}
		homes[thread] = at
		_, waits := l.rows[j.Chat]
		some = some || !waits
	}
	p.mu.Lock()
	silent := false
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
	if some && o.a.Has(o.operator) { // it may wait for a setup change
		src, ok := o.a.Source(o.operator, front.SourceApp)
		l.jobs = ok && src.Channel == front.ChannelApp
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gen != gen {
		p.wake()
		return true, nil
	}
	chats := map[int64]bool{}
	for thread, at := range homes {
		if j := p.jobs[thread]; j != nil {
			j.home, j.topic = at.home, at.topic
			if at.home != nil {
				chats[at.home.Chat] = true
			}
		}
	}
	p.expire(l.silent)
	for chat := range l.rows {
		chats[chat] = true
	}
	for chat := range p.open {
		chats[chat] = true
	}
	for chat := range chats {
		if s := p.open[chat]; s == nil || !s.claimed {
			p.set(chat, l)
		}
	}
	shown := map[string]bool{}
	for _, s := range p.open {
		shown[s.thread] = true
	}
	for thread, j := range p.jobs {
		if j.state() == "" && !shown[thread] {
			delete(p.jobs, thread)
		}
	}
	return len(p.open) > 0 || len(p.jobs) > 0, nil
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

// set makes a chat's open progress what l and the jobs say. p.mu is held, and
// drain may have run since l was read: that only concerns jobs.
func (p *progress) set(chat int64, l look) {
	var want *slot
	if row, ok := l.rows[chat]; ok {
		want = p.message(row)
	} else if l.jobs {
		want = p.latest(chat)
	}
	old := p.open[chat]
	if old != nil && want != nil && old.same(want) {
		changed := old.State != want.State || old.Message != want.Message || old.Topic != want.Topic
		old.State, old.Topic, old.Message, old.ref, old.group, old.untried = want.State, want.Topic, want.Message, want.ref, want.group, want.untried
		if changed {
			p.notify()
		}
		return
	}
	if old == nil && want == nil {
		return
	}
	if old != nil {
		p.end(chat, p.why(old, l))
	}
	if want != nil {
		now := time.Now()
		want.ID, want.Since = "p-"+strings.ToLower(trace.NewID(now)), now
		p.open[chat] = want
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

// message is the progress of a chat's oldest open message, if it has one.
func (p *progress) message(r openRow) *slot {
	s := &slot{Progress: Progress{Chat: r.Chat, Topic: r.Topic, Message: r.ID, State: ProgressWaiting}, ref: r.Ref, group: r.Group.Key, untried: r.Tries == 0}
	switch {
	case !p.there || r.answered:
		return nil
	case r.Transcript == applog.TranscriptFailed:
		// Its line comes at once. One that was open stays for it to end.
		old := p.open[r.Chat]
		if old == nil || !old.same(s) {
			return nil
		}
		s.State = old.State
	case r.Transcript == applog.TranscriptPending:
		s.State = ProgressTranscribing
	case r.Ref == p.thinking:
		s.State = ProgressThinking
	}
	return s
}

// latest is the progress of the chat's job that changed last.
func (p *progress) latest(chat int64) *slot {
	var best *job
	var thread string
	for t, j := range p.jobs {
		if j.home != nil && j.home.Chat == chat && j.state() != "" && (best == nil || j.changed > best.changed) {
			best, thread = j, t
		}
	}
	if best == nil {
		return nil
	}
	return &slot{Progress: Progress{Chat: chat, Topic: best.topic, Message: best.home.Row, State: best.state()}, thread: thread}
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
	_, taken := l.rows[old.Chat]
	switch {
	case taken: // a message of the operator took its place
		return OutcomeReplaced
	case j != nil && (j.home == nil || j.home.Chat != old.Chat): // it goes on elsewhere
		return OutcomeReplaced
	case !l.jobs:
		return OutcomeFailed
	case j == nil:
		return OutcomeNoMessage
	case j.state() == "":
		return j.outcome
	}
	return OutcomeReplaced // by another job
}
