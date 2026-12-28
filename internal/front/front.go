package front

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Session is one long-lived model session. Turns are sequential.
type Session interface {
	Turn(ctx context.Context, text string) (Answer, error)
	Close() error
}

// StartFunc starts a session with a model and a system prompt. ctx bounds
// only the start.
type StartFunc func(ctx context.Context, model, systemPrompt string) (Session, error)

// Answer is what one turn of a session produced.
type Answer struct {
	Raw       string
	SessionID string
	Model     string
	Thinking  []string
	// TTFT is the time to the first text; FirstWords the time to the first
	// character of the first block's body, when speech could start.
	TTFT, FirstWords, Total time.Duration
	Usage                   Usage
	CostUSD                 float64
	Compacted               bool
}

// Usage counts a turn's tokens.
type Usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

// Note kinds and urgencies.
const (
	NoteTell = "tell"
	NoteAsk  = "ask"
	NoteCall = "call"
	NoteHold = "hold"
)

var (
	noteKinds = []string{NoteTell, NoteAsk, NoteCall, NoteHold}
	urgencies = []string{"low", "normal", "high"}
)

// Msg is something the operator said.
type Msg struct {
	// ID is the gateway's id; deliveries name it in Re.
	ID     string
	Source string
	// Chat is the iOS app's chat it was written in; 0 elsewhere.
	Chat    int64
	Text    string
	At      time.Time // now when zero
	STTConf float64   // speech-to-text confidence, for voice
	// ReplyTo says the message was sent as a reply to an earlier one: it is
	// the id of the brain's note that one carried, or, when it carried none
	// or nothing is known of it, any other text. Empty: not a reply. A reply
	// answers no question but the one it replies to.
	ReplyTo string
	// Context is what the app's chat was about before it; nil when there is
	// nothing to tell.
	Context *Context
	// Quoted is the text of what ReplyTo names when that is no note: the Front
	// is shown how it began.
	Quoted string
	// Forwarded says the operator forwarded it: the words may be someone
	// else's, so they answer no question and allow nothing.
	Forwarded bool
	// ByOther says that someone else than the operator wrote it, in their
	// chat: it allows nothing.
	ByOther bool
	// Said is Text without the lines that name files, and Files are those that
	// are kept. They are for who shows the message elsewhere (docs/ios-app.md,
	// "Rows from other channels"); the Front reads only Text.
	Said  string
	Files []File
	// Kept says that its gateway keeps it until it is answered, over restarts
	// too: nothing comes of the answer before its items are written. When they
	// can't be, Handle returns ErrNotStored with the output.
	Kept bool
}

// StoreWait is how long a write may hold up what the operator's other channels
// wait for too, their turn or the telling of news. What isn't stored by then is
// tried again beside them.
const StoreWait = 5 * time.Second

// ErrNotStored says that a turn answered, but its items could not be written:
// its tasks and deliveries wait for Output.Stored.
var ErrNotStored = errors.New("front: the answer's items could not be written")

// Note is news or a question from a brain job.
type Note struct {
	// ID is the job's id for the note; deliveries name it in Re.
	ID string
	// Thread is the job's id; empty when there is no job to answer.
	Thread  string
	Kind    string // NoteTell, NoteAsk, NoteCall or NoteHold
	Urgency string // low, normal (when empty) or high
	// Via is the brain's hint for how to reach the operator: text, voice
	// or call. The Front's rules still decide.
	Via  string
	Text string
	// Content is what the operator asked for (a menu, a list, a draft), to
	// pass on whole: the Front may copy it, unlike Text.
	Content string `json:",omitempty"`
	// Default is what the brain does if a question is not answered before
	// Expires; both are empty for other kinds.
	Default string
	Expires time.Time
	At      time.Time // now when zero
	// Files go to the operator with the note's first written delivery, or
	// on their own when it has none.
	Files []attachment.Attachment
	// Reminds is the id of the question's note, when the note says that the
	// question is still open: a reply to this one answers that one.
	Reminds string `json:",omitempty"`
	// Waiting says that the job waits for a free turn: not its result, never a
	// reason to call, and not given again after a restart.
	Waiting bool `json:",omitempty"`
	// Withdrawn, when set, says that the note is no longer true, such as a
	// waiting job's that has started: what is not out yet of it is dropped.
	Withdrawn func() bool `json:"-"`
	// Expired says that the question ran out unanswered. Config.FindNote sets
	// it; it is not part of the note as stored.
	Expired bool `json:"-"`
}

// nameTheQuestion goes with a note that has Reminds, in the envelope.
const nameTheQuestion = "(Whoever passes this on must name what the question is about: the operator may be thinking of another one.)"

func (n Note) withdrawn() bool { return n.Withdrawn != nil && n.Withdrawn() }

// Input is everything that arrived for the operator since the last turn.
type Input struct {
	// Status replaces the operator's status; nil leaves it as it is.
	Status Status
	// Live sets live sources (calls) active or not.
	Live map[string]bool
	// Greeted is what was already said on an active live source without a
	// turn (a call's greeting, played as the call connected), by source.
	Greeted map[string]string
	Msgs    []Msg
	Notes   []Note
	// Plain passes the notes on as they are, without the model, as the
	// fallback of a turn does: it was given them too often.
	Plain bool
}

// Delivery is something to say: a reply, a send or a call.
type Delivery struct {
	Kind   string // KindReply, KindSend or KindCall
	Target string // source id
	// Re is the Msg or Note id it answers; Note tells which.
	Re     string
	Note   bool
	Text   string
	Bubble string // desktop bubble, when the source has one
	// Files go with it: the files of the note it delivers.
	Files []attachment.Attachment
	// N is its number in the turn, from 1; its item carries it as n.
	N int
	// Spoken says that Target's output is heard, so Text can have audio tags.
	// A gateway goes by it: it must not ask the live assistants for the source
	// while it delivers, since a setup change they wait for waits for it.
	Spoken bool
	// Home is the app's source that gets the text when a call can't be made;
	// empty: the call's companion does.
	Home string
	// Job is the brain job whose note it delivers, when that has a home in the
	// app (Config.Home).
	Job string
	// Stored is the turn's Output.Stored.
	Stored func(context.Context) error
	// Seen, when set, is for the gateway to call once the text has arrived where
	// the operator can see or hear it, with the source it arrived on: not when it
	// is only queued, and never when it failed. In the iOS app that is a chat
	// (InChat), and it is called for each that shows the text. It doesn't block.
	Seen func(source string)
	// Lost, when set, is for the gateway to call when a text it took is not sent
	// after all, as Telegram can say later. It doesn't block either.
	Lost func()
}

// Arrived calls Seen, when it is set, for a delivery that arrived on source.
func (d Delivery) Arrived(source string) {
	if d.Seen != nil {
		d.Seen(source)
	}
}

// NotSent calls Lost, when it is set, for a delivery that arrived nowhere.
func (d Delivery) NotSent() {
	if d.Lost != nil {
		d.Lost()
	}
}

// Task is work for the brain.
type Task struct {
	// Re is the Msg or Note id that led to it.
	Re string
	// Thread is the job: a new id for a new task, the job's own id for a
	// continuation.
	Thread string
	New    bool
	Text   string
	// Said is what the operator wrote or said, word for word, when the task
	// answers their message: Text is the Front's own words for it, which
	// can lose a name ("ybreakfast" read as "breakfast").
	Said string
	// At is when they wrote or said it, not when the Front got to it; zero
	// without Said.
	At time.Time
	// ReplyTo is that message's Msg.ReplyTo.
	ReplyTo string
	// Forwarded and ByOther are that message's.
	Forwarded, ByOther bool
	// Source is where they said it; empty for a task that answers a note, which
	// is of the job Job.
	Source, Job string
	// Chat is that message's Msg.Chat.
	Chat int64
}

// Output is what a turn produced. Delivering and running tasks belong to
// the caller.
type Output struct {
	// Turn is the turn's span id in the items.
	Turn       string
	Deliveries []Delivery
	Tasks      []Task
	// Hangup are the live sources (calls) to end once the deliveries have
	// gone out.
	Hangup []string
	// Problems lists what stayed wrong after the retries.
	Problems []string
	// Stored waits until the items of the answer are written, all of them or
	// none, and returns the write's error; called again, it tries again. Nil
	// when the turn has no answer.
	Stored func(context.Context) error
}

// Config configures a Front.
type Config struct {
	Catalog Catalog
	// Advise, when set, asks a stronger model (the brain's advisor) how to
	// answer when a turn still leaves something unanswered after its
	// retries (see rescue.go).
	Advise func(ctx context.Context, prompt, text string) (string, float64, error)
	// Persona is the merged persona.
	Persona  persona.Persona
	Operator persona.Operator
	Start    StartFunc
	// Sink receives the items; trace.Discard when nil.
	Sink trace.Sink
	// Memory is the operator's memory (docs/memory.md); nil for none.
	Memory Memory
	// FindNote returns the brain's note of that id to the operator, for a
	// reply to it: the zero Note when there is none. Nil: none is known.
	FindNote func(ctx context.Context, id string) (Note, error)
	// Home returns the iOS app's source a job was asked on, or "" when it was
	// asked elsewhere (docs/ios-app.md, "Answers stay in the app"). It must not
	// ask the live assistants. Nil: no job has a home.
	Home func(ctx context.Context, job string) (string, error)
	// NoWork says there is no brain to take tasks now: they are refused, and
	// the operator is told.
	NoWork bool
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	Log *slog.Logger
}

// Memory is the operator's memory as the Front reads it: the memory block
// and the revision it shows. *memory.Reader implements it.
type Memory interface {
	Prompt(ctx context.Context) (text, rev string, err error)
}

// Front is one operator's Front. Handle is safe for concurrent use; turns
// run one at a time.
type Front struct {
	cfg Config
	loc *time.Location // the operator's zone: the envelope's times are in it
	mu  sync.Mutex

	session     Session
	lastTurn    time.Time // when the session last had a turn, or started
	prompt      string    // the session's system prompt
	startedAt   time.Time
	sessionSpan string
	sessionID   string
	model       string

	status Status          // current
	shown  Status          // as the session last saw it
	live   map[string]bool // live source → active
	// pendingLive and receipts go out with the next turn.
	pendingLive []liveLine
	receipts    []receipt
	// diverted go out with the next turn too. They have a lock of their own:
	// a delivery tells of them while a turn may hold mu.
	divertedMu sync.Mutex
	diverted   []divertedLine

	// Short ids, per session (a restart keeps them).
	nMsg, nNote, nThread int
	threadShort          map[string]string // job → tN
	threadJob            map[string]string // tN → job
	// threadAs is the form the operator asked a job's result in (voice
	// or text), from its task's as.
	threadAs map[string]string

	// recent is the end of the conversation, for a restarted session's
	// recap; restart makes the next session one; recap sends it with the
	// next turn.
	recent  []recapLine
	restart string
	recap   bool
	// memRev is the memory revision the session last saw.
	memRev string
	// told are the chats of the app whose Context the session has, by their keys,
	// with the number of the last message from each.
	told map[string]int
	// held are the items of the answer being applied (hold).
	held []trace.Item
}

// New returns a Front. The session starts with the first turn.
func New(cfg Config) (*Front, error) {
	if err := cfg.Catalog.Validate(); err != nil {
		return nil, err
	}
	if err := errors.Join(cfg.Persona.Validate(), cfg.Operator.Validate()); err != nil {
		return nil, fmt.Errorf("front: %w", err)
	}
	if cfg.Start == nil {
		return nil, errors.New("front: no session starter")
	}
	if cfg.Sink == nil {
		cfg.Sink = trace.Discard
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	cfg.Operator = cfg.Operator.WithDefaults()
	loc, _ := cfg.Operator.Location() // validated above
	return &Front{cfg: cfg, loc: loc, status: Status{}, live: map[string]bool{}}, nil
}

// Close ends the session.
// SessionPrompt returns the running session's system prompt and model, and
// when it started; all empty with no session.
func (f *Front) SessionPrompt() (prompt, model string, started time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.session == nil {
		return "", "", time.Time{}
	}
	return f.prompt, f.model, f.startedAt
}

// Warm starts the session now, so the first message doesn't wait for it.
func (f *Front) Warm(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ensureSession(ctx)
}

// Recycle replaces a session that had no turn for Settings.Idle with a
// fresh, warm one; it reports whether it did. The new session starts with a
// clean context: the operator's next words begin a new conversation anyway.
func (f *Front) Recycle(ctx context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.session == nil || f.cfg.Now().Sub(f.lastTurn) < f.cfg.Catalog.Settings.Idle() {
		return false, nil
	}
	if err := f.session.Close(); err != nil {
		f.cfg.Log.Warn("front.session.close", "err", err)
	}
	f.session = nil
	return true, f.ensureSession(ctx)
}

func (f *Front) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.session == nil {
		return nil
	}
	err := f.session.Close()
	f.session = nil
	return err
}

// turn holds one turn's items under their short ids.
type turn struct {
	span  string
	msgs  map[string]Msg
	notes map[string]Note
	order []string          // short ids, messages first
	cause map[string]string // short id → item id
	// reports are the last answer's findings of the live checks.
	reports []map[string]any
	// filed are the notes whose files went out with a delivery.
	filed map[string]bool
	// homes are the app's sources that the notes of jobs asked there go to, by
	// the note's own id.
	homes map[string]string
}

// Handle runs one turn. Input with no messages or notes only updates the
// status and the live sources; they reach the session with the next turn.
func (f *Front) Handle(ctx context.Context, in Input) (Output, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(in); err != nil {
		return Output{}, err
	}
	if in.Status != nil && !in.Status.Equal(f.status) {
		f.status = maps.Clone(in.Status)
		f.emit(trace.Item{Type: "operator.status", Data: map[string]any{"status": f.status}})
	}
	for _, src := range slices.Sorted(maps.Keys(in.Live)) {
		f.setLive(src, in.Live[src], "")
	}
	for _, src := range slices.Sorted(maps.Keys(in.Greeted)) {
		f.greeted(src, in.Greeted[src])
	}
	in.Notes = slices.DeleteFunc(slices.Clone(in.Notes), Note.withdrawn)
	if len(in.Msgs)+len(in.Notes) == 0 {
		return Output{}, nil
	}
	if in.Plain {
		t := f.keep(ctx, in)
		out := Output{Turn: t.span}
		f.finish(t, f.withFallback(t, nil, nil), &out)
		return out, nil
	}
	// One limit for all the tries from here: see messageLimit. The starts run
	// under ctx, each with its own startLimit. Ending a hung process is not
	// counted in messageLimit either: it can add about 30 seconds to it.
	mctx, cancel := context.WithTimeoutCause(ctx, messageLimit, errOutOfTime)
	defer cancel()
	if err := f.ensureSession(ctx); err != nil {
		if ctx.Err() != nil {
			f.keep(ctx, in) // the turn was ended before it began
			return Output{}, err
		}
		return kept(ctx, in)(f.failed(ctx, f.keep(ctx, in), nil, err))
	}
	return kept(ctx, in)(f.turn(ctx, mctx, in))
}

// kept makes sure that the answer to a message its gateway keeps is written
// before anything comes of it. A stop doesn't end that; StoreWait does, as the
// operator's next turn waits for this one, whichever channel it is from.
func kept(ctx context.Context, in Input) func(Output, error) (Output, error) {
	return func(out Output, err error) (Output, error) {
		if out.Stored == nil || !slices.ContainsFunc(in.Msgs, func(m Msg) bool { return m.Kept }) {
			return out, err
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreWait)
		defer cancel()
		if serr := out.Stored(sctx); serr != nil {
			return out, errors.Join(fmt.Errorf("%w: %w", ErrNotStored, serr), err)
		}
		return out, err
	}
}

// turn is Handle's turn, with a session. mctx bounds its tries.
func (f *Front) turn(ctx, mctx context.Context, in Input) (Output, error) {
	f.lastTurn = f.cfg.Now()
	recap := f.takeRecap()

	t := &turn{span: f.newID(), msgs: map[string]Msg{}, notes: map[string]Note{}, cause: map[string]string{}, filed: map[string]bool{},
		homes: f.homes(ctx, in.Notes)}
	env := envelope{fields: f.fieldOrder()}
	context := ""
	now := f.cfg.Now()
	for _, m := range in.Msgs {
		if m.At.IsZero() {
			m.At = now
		}
		m.At = m.At.In(f.loc)
		f.nMsg++
		id := "m" + strconv.Itoa(f.nMsg)
		t.msgs[id], t.order = m, append(t.order, id)
		t.cause[id] = f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorOperator, ID: f.cfg.Operator.ID},
			Type: "operator.message", Source: m.Source,
			Data: messageData(m, id, m.At)})
		if src, _ := f.cfg.Catalog.Source(m.Source); src.Live && !f.live[m.Source] {
			f.setLive(m.Source, true, t.span) // a message from a call means the call is on
		}
		context += f.context(m)
		env.msgs = append(env.msgs, envMsg{id: id, source: m.Source, topic: topicOf(m), text: m.Text, at: m.At, sttConf: m.STTConf, reply: f.replyTo(ctx, m), forwarded: m.Forwarded})
	}
	for _, n := range in.Notes {
		if n.At.IsZero() {
			n.At = now
		}
		n.At = n.At.In(f.loc)
		if n.Urgency == "" {
			n.Urgency = "normal"
		}
		f.nNote++
		id := "n" + strconv.Itoa(f.nNote)
		t.notes[id], t.order = n, append(t.order, id)
		short := ""
		if n.Thread != "" {
			short = f.shortThread(n.Thread)
		}
		t.cause[id] = f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorBrain}, Type: "brain.note", Thread: n.Thread,
			Data: noteData(n, id)})
		said := n.Text
		// Only here: the fallback passes a note's text on to the operator.
		if n.Reminds != "" {
			said += "\n" + nameTheQuestion
		}
		env.notes = append(env.notes, envNote{id: id, thread: short, kind: n.Kind, urgency: n.Urgency, via: n.Via, as: f.threadAs[n.Thread], text: said, content: n.Content, def: n.Default, waiting: n.Waiting,
			expires: n.Expires, at: n.At, files: fileNames(n.Files)})
	}
	if len(f.status) > 0 && !f.status.Equal(f.shown) {
		env.status = f.status
		f.shown = maps.Clone(f.status)
	}
	env.live, env.started = f.pendingLive, f.receipts
	f.pendingLive, f.receipts = nil, nil
	env.diverted = f.takeDiverted()
	text := f.memory(ctx) + recap + context + env.render()
	var causes []string
	for _, id := range t.order {
		causes = append(causes, t.cause[id])
	}
	f.emit(trace.Item{Span: t.span, Parent: f.sessionSpan, CausedBy: causes, Actor: f.actor(), Type: "front.turn",
		Data: map[string]any{"envelope": text}})

	ans, err := f.ask(ctx, mctx, text)
	f.emitAnswer(t, ans)
	if cause, _ := claudefail.Of(err); err != nil && ctx.Err() == nil && (!cause.Lasting() || cause == claudefail.SignIn) {
		// Once more on a fresh session, with a recap: the operator still gets
		// an answer. A usage limit or missing credit would only be met again, and
		// claude has retried an overloaded service itself. A new session reads the
		// credential anew.
		_ = f.fail(t, err)
		if serr := f.ensureSession(ctx); serr != nil {
			return f.failed(ctx, t, nil, serr)
		}
		if len(f.status) > 0 {
			env.status, f.shown = f.status, maps.Clone(f.status)
		}
		env.live, f.pendingLive = f.pendingLive, nil
		context = "" // this session has none of it
		for _, m := range in.Msgs {
			context += f.context(m)
		}
		text = f.memory(ctx) + f.takeRecap() + context + env.render()
		f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.turn",
			Data: map[string]any{"envelope": text, "retry": true}})
		ans, err = f.ask(ctx, mctx, text)
		f.emitAnswer(t, ans)
	}
	if err != nil {
		return f.failed(ctx, t, nil, err)
	}
	compacted := ans.Compacted
	blocks, problems := f.review(t, ans.Raw)
	var attempts []attempt
	for range f.cfg.Catalog.Settings.Retries {
		if len(problems) == 0 {
			break
		}
		attempts = append(attempts, attempt{raw: ans.Raw, problems: problems})
		f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.rejected",
			Data: map[string]any{"raw": ans.Raw, "problems": problems}})
		ans, err = f.ask(ctx, mctx, retryText(problems))
		f.emitAnswer(t, ans)
		if err != nil {
			return f.failed(ctx, t, blocks, err)
		}
		compacted = compacted || ans.Compacted
		blocks, problems = f.review(t, ans.Raw)
	}
	if len(problems) > 0 && len(unanswered(t, blocks)) > 0 {
		// Still unanswered: advice from a stronger model, and one more try.
		attempts = append(attempts, attempt{raw: ans.Raw, problems: problems})
		if advice := f.advise(mctx, t, text, attempts); advice != "" {
			f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.rejected",
				Data: map[string]any{"raw": ans.Raw, "problems": problems, "advised": true}})
			ans, err = f.ask(ctx, mctx, retryText(problems)+"\n<advice>"+bodyEscaper.Replace(advice)+"</advice>")
			f.emitAnswer(t, ans)
			if err != nil {
				return f.failed(ctx, t, blocks, err)
			}
			compacted = compacted || ans.Compacted
			blocks, problems = f.review(t, ans.Raw)
		}
		// Whatever is still unanswered gets a plain fallback.
		blocks = f.withFallback(t, blocks, nil)
	}

	// A turn that was ended leaves no block, whatever it got to: its messages
	// and notes are still unanswered, and are given again after a restart.
	if err := ctx.Err(); err != nil {
		return f.failed(ctx, t, nil, err)
	}

	out := Output{Turn: t.span, Problems: problems}
	for _, c := range t.reports {
		f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.check", Data: c})
	}
	f.finish(t, blocks, &out)
	for _, p := range problems {
		f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.problem", Data: map[string]any{"problem": p}})
	}
	if compacted {
		// The session summarised its own context: start a fresh one with our recap instead, which keeps the
		// persona's prompt whole and the short ids it knows.
		f.endSession(t.span, "compacted")
	}
	return out, nil
}

// keep records the messages and notes of a turn that did not begin, so that
// they are known to be unanswered, and returns them as a turn: a session that
// did not start still owes its fallbacks. No session saw them, so their short
// ids are only that turn's.
func (f *Front) keep(ctx context.Context, in Input) *turn {
	now := f.cfg.Now()
	t := &turn{span: f.newID(), msgs: map[string]Msg{}, notes: map[string]Note{}, cause: map[string]string{}, filed: map[string]bool{},
		homes: f.homes(ctx, in.Notes)}
	for i, m := range in.Msgs {
		if m.At.IsZero() {
			m.At = now
		}
		id := "m" + strconv.Itoa(i+1)
		t.msgs[id], t.order = m, append(t.order, id)
		if src, _ := f.cfg.Catalog.Source(m.Source); src.Live && !f.live[m.Source] {
			f.setLive(m.Source, true, t.span) // a message from a call means the call is on
		}
		t.cause[id] = f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorOperator, ID: f.cfg.Operator.ID},
			Type: "operator.message", Source: m.Source,
			Data: messageData(m, "", m.At.In(f.loc))})
	}
	for i, n := range in.Notes {
		if n.At.IsZero() {
			n.At = now
		}
		id := "n" + strconv.Itoa(i+1)
		t.notes[id], t.order = n, append(t.order, id)
		t.cause[id] = f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorBrain}, Type: "brain.note", Thread: n.Thread, Data: noteData(n, "")})
	}
	return t
}

// messageData is an operator.message item's data; short is the session's id
// for the message, when it has one. A restart reads the message back from it,
// so it keeps that it was a reply. Without files the words are all of its text.
func messageData(m Msg, short string, at time.Time) map[string]any {
	d := map[string]any{"id": m.ID, "text": m.Text, "stt_conf": m.STTConf, "at": at}
	if short != "" {
		d["short"] = short
	}
	if m.Chat > 1 {
		d["chat"] = m.Chat // the conversations of the app's topics are kept apart by it
	}
	if m.ReplyTo != "" {
		d["reply_to"] = m.ReplyTo
	}
	if m.Forwarded {
		d["forwarded"] = true
	}
	if m.ByOther {
		d["by_other"] = true
	}
	if len(m.Files) > 0 {
		d["said"], d["files"] = m.Said, m.Files
	}
	return d
}

// check rejects input the caller got wrong.
func (f *Front) check(in Input) error {
	c := f.cfg.Catalog
	var errs []error
	if in.Status != nil {
		if err := c.ValidateStatus(in.Status); err != nil {
			errs = append(errs, err)
		}
	}
	for src := range in.Live {
		if s, ok := c.Source(src); !ok || !s.Live {
			errs = append(errs, fmt.Errorf("%q is not a live source", src))
		}
	}
	for src := range in.Greeted {
		if s, ok := c.Source(src); !ok || !s.Live {
			errs = append(errs, fmt.Errorf("greeted: %q is not a live source", src))
		}
	}
	ids := map[string]bool{}
	for _, m := range in.Msgs {
		if _, ok := c.Source(m.Source); !ok {
			errs = append(errs, fmt.Errorf("message %q: unknown source %q", m.ID, m.Source))
		}
		if m.ID == "" || ids[m.ID] {
			errs = append(errs, fmt.Errorf("message id %q is empty or repeated", m.ID))
		}
		ids[m.ID] = true
	}
	for _, n := range in.Notes {
		if !slices.Contains(noteKinds, n.Kind) {
			errs = append(errs, fmt.Errorf("note %q: kind %q is not one of %v", n.ID, n.Kind, noteKinds))
		}
		if n.Urgency != "" && !slices.Contains(urgencies, n.Urgency) {
			errs = append(errs, fmt.Errorf("note %q: urgency %q is not one of %v", n.ID, n.Urgency, urgencies))
		}
		if n.ID == "" || ids[n.ID] {
			errs = append(errs, fmt.Errorf("note id %q is empty or repeated", n.ID))
		}
		ids[n.ID] = true
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("front: %w", err)
	}
	return nil
}

func (f *Front) fieldOrder() []string {
	out := make([]string, len(f.cfg.Catalog.Status))
	for i, fl := range f.cfg.Catalog.Status {
		out[i] = fl.Name
	}
	return out
}

func (f *Front) setLive(src string, active bool, span string) {
	if prev, ok := f.live[src]; ok && prev == active {
		return
	}
	f.live[src] = active
	f.pendingLive = append(f.pendingLive, liveLine{source: src, active: active})
	f.emit(trace.Item{Span: span, Type: "source.status", Source: src, Data: map[string]any{"active": active}})
}

// greeted puts what was said on an active live source into its status line
// for the next turn.
func (f *Front) greeted(src, text string) {
	if !f.live[src] || strings.TrimSpace(text) == "" {
		return
	}
	for i := range f.pendingLive {
		if f.pendingLive[i].source == src && f.pendingLive[i].active {
			f.pendingLive[i].said = text
			return
		}
	}
	f.pendingLive = append(f.pendingLive, liveLine{source: src, active: true, said: text})
}

func (f *Front) shortThread(job string) string {
	if s, ok := f.threadShort[job]; ok {
		return s
	}
	f.nThread++
	s := "t" + strconv.Itoa(f.nThread)
	f.threadShort[job], f.threadJob[s] = s, job
	return s
}

// ensureSession starts a session with a freshly rendered prompt. A new
// session knows nothing: short ids start over and the status and live
// sources are sent again.
func (f *Front) ensureSession(ctx context.Context) error {
	if f.session != nil {
		return nil
	}
	prompt, err := RenderPrompt(f.cfg.Catalog, f.cfg.Persona, f.cfg.Operator)
	if err != nil {
		return err
	}
	model := f.cfg.Catalog.Settings.Model
	sctx, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel() // it bounds only the start: the session outlives it
	s, err := f.cfg.Start(sctx, model, prompt)
	if err != nil {
		err = overran(ctx, sctx, startLimit, err)
		f.emit(trace.Item{Type: "front.problem", Data: map[string]any{"problem": "session start: " + err.Error()}})
		return fmt.Errorf("front: start session: %w", err)
	}
	f.session, f.model, f.sessionID = s, model, ""
	f.lastTurn, f.startedAt, f.prompt = f.cfg.Now(), f.cfg.Now(), prompt
	if f.restart == "" || f.threadShort == nil {
		f.nMsg, f.nNote, f.nThread = 0, 0, 0
		f.threadShort, f.threadJob, f.threadAs = map[string]string{}, map[string]string{}, map[string]string{}
		f.recent, f.receipts = nil, nil
	}
	f.recap, f.restart = f.restart != "" && len(f.recent) > 0, ""
	said := map[string]string{} // a greeting not yet shown stays
	for _, l := range f.pendingLive {
		if l.said != "" {
			said[l.source] = l.said
		}
	}
	f.shown, f.pendingLive, f.memRev, f.told = nil, nil, "", map[string]int{}
	for _, src := range slices.Sorted(maps.Keys(f.live)) {
		if f.live[src] {
			f.pendingLive = append(f.pendingLive, liveLine{source: src, active: true, said: said[src]})
		}
	}
	sum := sha256.Sum256([]byte(prompt))
	f.sessionSpan = f.newID()
	f.emit(trace.Item{Span: f.sessionSpan, Actor: f.actor(), Type: "front.session",
		Data: map[string]any{"model": model, "routing": f.cfg.Catalog.Settings.Routing, "persona": f.cfg.Persona.ID,
			"prompt_hash": hex.EncodeToString(sum[:]), "prompt_ref": f.cfg.Catalog.PromptRef, "prompt": prompt}})
	return nil
}

// finish turns a turn's blocks into what it delivers and hands over.
func (f *Front) finish(t *turn, blocks []Block, out *Output) {
	for _, b := range blocks {
		f.apply(t, blocks, b, out)
	}
	f.fileLeftovers(t, blocks, out)
	f.release(out)
	f.remember(t, *out)
}

// failed ends a turn whose session failed: what blocks leave unanswered
// gets its fallback, so the operator isn't left in silence.
func (f *Front) failed(ctx context.Context, t *turn, blocks []Block, err error) (Output, error) {
	out := Output{Turn: t.span}
	if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		// A stop that ends the session with another error is still a stop: the
		// message is answered after the restart.
		err = errors.Join(err, ctx.Err())
	}
	if ctx.Err() == nil {
		blocks = f.withFallback(t, blocks, err)
		for _, b := range blocks {
			f.apply(t, blocks, b, &out)
		}
		f.release(&out)
		f.remember(t, out)
	}
	return out, f.fail(t, err)
}

// fail records a broken turn and drops the session: the next turn starts a
// new one.
func (f *Front) fail(t *turn, err error) error {
	f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.problem",
		Data: causeData(map[string]any{"problem": "session: " + err.Error()}, err)})
	f.endSession(t.span, "failed")
	return fmt.Errorf("front: turn: %w", err)
}

// endSession closes the session so that the next turn restarts it: with
// the same short ids, the status and live sources again, and a recap.
func (f *Front) endSession(span, reason string) {
	if f.session == nil {
		return
	}
	if cerr := f.session.Close(); cerr != nil {
		f.cfg.Log.Warn("front.session.close", "err", cerr)
	}
	f.session, f.restart = nil, reason
	f.emit(trace.Item{Span: span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.restart",
		Data: map[string]any{"reason": reason, "recap": len(f.recent)}})
}

func (f *Front) emitAnswer(t *turn, a Answer) {
	if a.SessionID != "" {
		f.sessionID = a.SessionID
	}
	if a.Model != "" {
		f.model = a.Model
	}
	for _, th := range a.Thinking {
		f.emit(trace.Item{Span: t.span, Actor: f.actor(), Type: "front.thinking", Data: map[string]any{"text": th}})
	}
	f.emit(trace.Item{Span: t.span, Actor: f.actor(), Type: "front.output", Data: map[string]any{
		"raw": a.Raw, "ttft_ms": ms(a.TTFT), "first_words_ms": ms(a.FirstWords), "total_ms": ms(a.Total),
		"usage": a.Usage, "cost_usd": a.CostUSD, "compacted": a.Compacted}})
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func (f *Front) actor() trace.Actor {
	return trace.Actor{Kind: trace.ActorFront, ID: f.cfg.Persona.ID, Model: f.model, Session: f.sessionID}
}

func (f *Front) newID() string { return trace.NewID(f.cfg.Now()) }

// emit sends an item and returns its id. Items without an actor are the
// runtime's.
func (f *Front) emit(it trace.Item) string {
	it = f.stamp(it)
	f.cfg.Sink.Emit(it)
	return it.ID
}

// stamp gives an item its id, time and operator.
func (f *Front) stamp(it trace.Item) trace.Item {
	it.ID, it.TS, it.Trace = f.newID(), f.cfg.Now(), f.cfg.Operator.ID
	if it.Actor.Kind == "" {
		it.Actor = trace.Actor{Kind: trace.ActorRuntime}
	}
	return it
}

// review parses an answer, picks targets in implied routing and returns the
// blocks that can be used and what is wrong with the answer. A message whose
// tasks were all refused has no usable block.
func (f *Front) review(t *turn, raw string) ([]Block, []string) {
	p := Parse(raw)
	var problems []string
	for _, s := range p.Stray {
		problems = append(problems, fmt.Sprintf("text outside any block: %q", shorten(s)))
	}
	problems = append(problems, p.Errors...)
	if f.cfg.Catalog.Settings.Routing == Implied {
		f.resolve(t, p.Blocks)
	}
	var valid []Block
	refused := map[string]bool{} // messages with a refused task
	for _, b := range p.Blocks {
		if why := f.blockProblem(t, b); why != "" {
			problems = append(problems, why)
			if b.Kind == KindTask {
				refused[t.asked(b.Re)] = true
			}
			continue
		}
		valid = append(valid, b)
	}
	for _, b := range valid {
		if b.Kind == KindTask {
			delete(refused, b.Re)
		}
	}
	problems = append(problems, handled(t, valid)...)
	problems = append(problems, f.formProblems(t, valid)...)
	problems = append(problems, f.inspect(t, valid)...)
	// What is said to a message with no task left would promise work that never
	// runs: without it the message is unanswered.
	return slices.DeleteFunc(valid, func(b Block) bool { return refused[b.Re] }), problems
}

// asked returns the message a refused task was for: the one it names, or the
// turn's only message when it names nothing of the turn; "" when neither.
func (t *turn) asked(re string) string {
	if _, ok := t.msgs[re]; ok {
		return re
	}
	if _, ok := t.notes[re]; !ok && len(t.msgs) == 1 {
		for id := range t.msgs {
			return id
		}
	}
	return ""
}

// inspect runs the live checks on what would be delivered: it returns the
// problems to send back, and keeps the ones only reported in t.reports.
func (f *Front) inspect(t *turn, blocks []Block) []string {
	checks := f.cfg.Catalog.Settings.Checks
	style, leaks := checks.StyleMode(), checks.LeakMode()
	t.reports = nil
	if style == CheckOff && leaks == CheckOff {
		return nil
	}
	var notes []string
	for _, n := range t.notes {
		notes = append(notes, n.Text)
		if n.Reminds != "" {
			notes = append(notes, nameTheQuestion)
		}
	}
	ids := f.shortIDs()
	var retry []string
	for _, b := range blocks {
		if b.Kind != KindReply && b.Kind != KindSend && b.Kind != KindCall {
			continue
		}
		tag := fmt.Sprintf("<%s re=%q>", b.Kind, b.Re)
		for _, c := range []struct {
			check, mode string
			found       func() []string
		}{
			{"style", style, func() []string { src, _ := f.cfg.Catalog.Source(b.Target); return StyleProblems(b, src) }},
			{"leaks", leaks, func() []string { return Leaks(b.AllText(), notes, ids) }},
		} {
			if c.mode == CheckOff {
				continue
			}
			found := c.found()
			if len(found) == 0 {
				continue
			}
			if c.mode == CheckRetry {
				retry = append(retry, fmt.Sprintf("%s: %s", tag, strings.Join(found, "; ")))
			}
			t.reports = append(t.reports, map[string]any{"check": c.check, "mode": c.mode, "kind": b.Kind,
				"re": b.Re, "target": b.Target, "problems": found})
		}
	}
	return retry
}

// onLiveCall says whether a block answers a message from an active live
// source, on that source when it is a reply.
func (f *Front) onLiveCall(t *turn, b Block) bool {
	m, ok := t.msgs[b.Re]
	if !ok {
		return false
	}
	src, _ := f.cfg.Catalog.Source(m.Source)
	if !src.Live || !f.live[src.ID] {
		return false
	}
	return b.Kind == KindNone || b.Kind == KindReply && b.Target == src.ID
}

// shortIDs are the session's short ids so far.
func (f *Front) shortIDs() map[string]bool {
	ids := map[string]bool{}
	for i := 1; i <= f.nMsg; i++ {
		ids["m"+strconv.Itoa(i)] = true
	}
	for i := 1; i <= f.nNote; i++ {
		ids["n"+strconv.Itoa(i)] = true
	}
	for s := range f.threadJob {
		ids[s] = true
	}
	return ids
}

// resolve sets the targets of implied routing: a reply goes to its
// message's source (its companion when that is a live source that ended), a
// send for a message to the source's companion, a send for a note by the
// note routes, and a call via CallVia.
func (f *Front) resolve(t *turn, blocks []Block) {
	c := f.cfg.Catalog
	for i, b := range blocks {
		switch {
		case b.Kind == KindNone || b.Kind == KindTask:
			continue
		case b.Kind == KindCall:
			blocks[i].Target = c.Settings.CallVia
		case t.notes[b.Re].ID != "":
			blocks[i].Target = c.noteTarget(f.status)
			if b.As == "" && b.Kind == KindSend {
				// The form the operator asked the job's result in.
				blocks[i].As = f.threadAs[t.notes[b.Re].Thread]
				b.As = blocks[i].As
			}
		case t.msgs[b.Re].ID != "":
			src, _ := c.Source(t.msgs[b.Re].Source)
			blocks[i].Target = src.ID
			if b.Kind == KindSend || (src.Live && !f.live[src.ID]) {
				blocks[i].Target = src.Companion
			}
		}
		if b.As != "" {
			blocks[i].Target = c.inForm(blocks[i].Target, b.As == AsVoice)
		}
	}
}

// AsVoice and AsText are a reply's or a send's as: the form the operator
// asked for.
const (
	AsVoice = "voice"
	AsText  = "text"
)

// inForm returns the source on target's channel that is spoken (or not),
// and can be used any time: target itself when it is.
func (c Catalog) inForm(target string, spoken bool) string {
	src, ok := c.Source(target)
	if !ok || src.Spoken() == spoken {
		return target
	}
	if !spoken {
		if comp, ok := c.Source(src.Companion); ok && !comp.Live && !comp.Spoken() {
			return comp.ID
		}
	}
	for _, s := range c.Sources {
		if s.Channel == src.Channel && !s.Live && s.Spoken() == spoken && s.Out != "" {
			return s.ID
		}
	}
	return target
}

func (f *Front) blockProblem(t *turn, b Block) string {
	c := f.cfg.Catalog
	tag := fmt.Sprintf("<%s re=%q>", b.Kind, b.Re)
	_, isMsg := t.msgs[b.Re]
	_, isNote := t.notes[b.Re]
	switch {
	case !isMsg && !isNote:
		return tag + ": no message or note in this turn has that id"
	case b.Hangup && !f.onLiveCall(t, b):
		return tag + `: hangup="yes" only answers a message from a call that is still on, with a reply on that call or a none`
	case b.Kind == KindNone:
		return ""
	case b.Kind == KindTask:
		if f.cfg.NoWork {
			return tag + ": no work can be started now; write no task, and say plainly that you can't do it now"
		}
		if b.Thread != "" {
			if _, ok := f.threadJob[b.Thread]; !ok {
				return fmt.Sprintf("%s: there is no thread %q", tag, b.Thread)
			}
		}
		if b.Text == "" {
			return tag + ": the task says nothing"
		}
		if b.As != "" && b.As != AsVoice && b.As != AsText {
			return fmt.Sprintf("%s: as is voice or text, not %q", tag, b.As)
		}
		return ""
	case b.Kind == KindReply && isNote:
		return tag + ": notes are never replied to; use send or call"
	case b.Target == "":
		return tag + ": no target"
	}
	src, ok := c.Source(b.Target)
	if !ok {
		return fmt.Sprintf("%s: unknown source %q", tag, b.Target)
	}
	switch {
	case b.As != "" && b.As != AsVoice && b.As != AsText:
		return fmt.Sprintf("%s: as is voice or text, not %q", tag, b.As)
	case b.As != "" && src.Spoken() != (b.As == AsVoice):
		return fmt.Sprintf("%s: %s has no %s source; leave as out", tag, src.Channel, b.As)
	}
	if b.Kind == KindCall && b.Target != c.Settings.CallVia {
		return fmt.Sprintf("%s: calls go via %s", tag, c.Settings.CallVia)
	}
	return ""
}

// handled checks that each message gets one reply or one none (or only
// sends, when its call has ended), and each note sends or calls, or one
// none.
func handled(t *turn, blocks []Block) []string {
	var out []string
	for _, id := range t.order {
		if p := answered(t, id, blocks); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// answered returns what is wrong with how blocks answer the message or
// note id, or "" when they answer it right.
func answered(t *turn, id string, blocks []Block) string {
	c := map[string]int{}
	for _, b := range blocks {
		if b.Re == id {
			c[b.Kind]++
		}
	}
	if _, isMsg := t.msgs[id]; isMsg {
		answer := c[KindReply] + c[KindNone]
		if (answer == 1 || answer == 0 && c[KindSend] > 0) && (c[KindNone] == 0 || c[KindSend]+c[KindCall] == 0) {
			return ""
		}
		return fmt.Sprintf("message %s needs one reply or one none (got %d reply, %d none, %d send)", id, c[KindReply], c[KindNone], c[KindSend])
	}
	outbound := c[KindSend] + c[KindCall]
	if c[KindReply] == 0 && (outbound > 0 && c[KindNone] == 0 || outbound == 0 && c[KindNone] == 1) {
		return ""
	}
	return fmt.Sprintf("note %s needs a send or a call, or one none (got %d reply, %d none, %d send, %d call)", id, c[KindReply], c[KindNone], c[KindSend], c[KindCall])
}

// apply turns one valid block of blocks into a delivery or a task, after the
// guards. Its items are held back until release.
func (f *Front) apply(t *turn, blocks []Block, b Block, out *Output) {
	c := f.cfg.Catalog
	msg, isMsg := t.msgs[b.Re]
	note := t.notes[b.Re]
	ext := note.ID
	if isMsg {
		ext = msg.ID
	}
	data := map[string]any{"kind": b.Kind, "re": ext, "short_re": b.Re, "text": b.Text}
	item := trace.Item{Span: t.span, CausedBy: []string{t.cause[b.Re]}, Actor: f.actor(), Type: "front.block"}
	if b.Hangup && isMsg && !slices.Contains(out.Hangup, msg.Source) {
		out.Hangup = append(out.Hangup, msg.Source)
		data["hangup"] = true
	}
	if t.homes[note.ID] != "" {
		data["job"] = note.Thread // a restart finds the job by it
	}
	if note.Waiting {
		data["waiting"] = true // a start doesn't store it late for the app
	}
	switch b.Kind {
	case KindNone:
		data["why"] = b.Why
	case KindTask:
		task := Task{Re: ext, Text: b.Text, Job: note.Thread}
		if isMsg {
			task.Said, task.At, task.ReplyTo, task.Source, task.Chat = msg.Text, msg.At, msg.ReplyTo, msg.Source, msg.Chat
			task.Forwarded, task.ByOther = msg.Forwarded, msg.ByOther
			data["source"] = msg.Source // where the task was said
		}
		if b.Thread != "" {
			task.Thread = f.threadJob[b.Thread]
		} else {
			task.New, task.Thread = true, f.newID()
			data["new"] = true
			f.receipts = append(f.receipts, receipt{re: b.Re, thread: f.shortThread(task.Thread)})
		}
		if b.As != "" {
			if f.threadAs == nil {
				f.threadAs = map[string]string{}
			}
			f.threadAs[task.Thread] = b.As
			data["as"] = b.As
		}
		item.Thread = task.Thread
		out.Tasks = append(out.Tasks, task)
	default:
		d := Delivery{Kind: b.Kind, Target: b.Target, Re: ext, Note: !isMsg, Text: b.Text, N: len(out.Deliveries) + 1}
		guard := func(rule, kind, target string) {
			f.hold(trace.Item{Span: t.span, Type: "runtime.guard", Source: target, Data: map[string]any{"rule": rule, "re": ext,
				"before": map[string]string{"kind": d.Kind, "target": d.Target}, "after": map[string]string{"kind": kind, "target": target}}})
			d.Kind, d.Target = kind, target
		}
		if note.withdrawn() { // while the model answered
			guard("the note was withdrawn", KindNone, d.Target)
			return
		}
		if note.Waiting && d.Kind == KindCall {
			guard("a waiting job is no reason to call", KindSend, c.noteTarget(f.status))
		}
		if src, _ := c.Source(d.Target); src.Live && !f.live[d.Target] && d.Kind != KindCall {
			guard("live source not active", d.Kind, src.Companion)
		}
		if d.Kind != KindReply {
			if bad, why := c.disturbs(f.status, d.Kind, d.Target, note.Urgency); bad {
				guard("do not disturb: "+why, KindSend, c.Settings.QuietTo)
			}
		}
		if home := t.homes[note.ID]; home != "" {
			d.Job = note.Thread
			home = f.inHome(home, cmp.Or(b.As, f.threadAs[note.Thread]), note.Urgency)
			switch {
			// A question is asked in the app only, so not in a call either, and
			// so is the note that says that it is still open.
			case d.Kind == KindCall && note.Kind != NoteAsk && note.Reminds == "":
				d.Home = c.inForm(home, false)
			case d.Kind == KindCall || d.Target != home:
				guard("answers stay in the app", KindSend, home)
			}
		} else {
			if target, rule := f.home(blocks, b, msg, isMsg, d); rule != "" {
				guard(rule, d.Kind, target)
			}
			if isMsg && d.Kind == KindCall && c.app(msg.Source) {
				d.Home = c.inForm(msg.Source, false)
			}
		}
		f.deliver(t, item, data, b, d, out)
		return
	}
	item.Data = data
	f.hold(item)
}

// deliver adds the delivery d of b to out, with its item. data is what every
// delivery of b has in its item.
func (f *Front) deliver(t *turn, item trace.Item, data map[string]any, b Block, d Delivery, out *Output) {
	src, _ := f.cfg.Catalog.Source(d.Target)
	data = maps.Clone(data)
	if b.HasBubble && src.BubbleMaxWords > 0 {
		d.Bubble = b.Bubble
		data["bubble"] = b.Bubble
	}
	if files := t.notes[b.Re].Files; len(files) > 0 && !t.filed[b.Re] && d.Kind != KindCall && !src.Spoken() {
		d.Files = files
		data["files"] = fileRefs(files)
		t.filed[b.Re] = true
	}
	if src.Spoken() {
		d.Spoken, data["spoken"] = true, true
	} else if from, _ := f.cfg.Catalog.Source(b.Target); from.Spoken() && d.Job != "" && d.Kind != KindCall {
		d.Text = speech.StripTags(d.Text) // written to be spoken, and shown in the app
		data["text"] = d.Text
	}
	data["kind"], data["target"], data["n"] = d.Kind, d.Target, d.N
	item.Source, item.Data = d.Target, data
	out.Deliveries = append(out.Deliveries, d)
	f.hold(item)
}

func shorten(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 80 {
		return string(r[:77]) + "..."
	}
	return s
}

// formProblems checks that a note of a job whose result the operator asked
// for as voice (or text) goes out in that form, when it goes out at all.
func (f *Front) formProblems(t *turn, blocks []Block) []string {
	c := f.cfg.Catalog
	var out []string
	for _, id := range t.order {
		n, isNote := t.notes[id]
		form := f.threadAs[n.Thread]
		if !isNote || form == "" {
			continue
		}
		sent, ok := false, false
		for _, b := range blocks {
			if b.Re != id || (b.Kind != KindSend && b.Kind != KindCall) {
				continue
			}
			sent = true
			src, _ := c.Source(b.Target)
			ok = ok || src.Spoken() == (form == AsVoice)
		}
		if sent && !ok {
			out = append(out, fmt.Sprintf("note %s: the operator asked for this as %s: send it to a %s source", id, map[string]string{AsVoice: "a voice note", AsText: "text"}[form], form))
		}
	}
	return out
}

// memory returns the memory block for the next turn: on a session's first
// turn and whenever the memory changed since. f.mu is held.
func (f *Front) memory(ctx context.Context) string {
	if f.cfg.Memory == nil {
		return ""
	}
	text, rev, err := f.cfg.Memory.Prompt(ctx)
	if err != nil {
		f.cfg.Log.Warn("front.memory", "err", err)
		return ""
	}
	if rev == f.memRev {
		return ""
	}
	f.memRev = rev
	if text == "" {
		return ""
	}
	return "<memory>\n" + body(text) + "\n</memory>\n"
}
