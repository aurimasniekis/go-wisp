// Package iosapp is the gateway of the iOS app (docs/ios-app.md, "From a send
// to an answer"). The app's log is its inbox and its outbox: a dispatcher per
// operator gives the messages waiting there to the live assistants, one turn
// at a time, and a delivery becomes rows of the log, whether or not a phone is
// connected. What a stop cut is taken up again at the next start.
package iosapp

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/talksort"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

const (
	// giveUpAfter is how long a message waits for an assistant, and how far
	// back a start looks for what a stop cut.
	giveUpAfter = 24 * time.Hour
	// maxTries is how often the Front is given one message.
	maxTries = 3
)

// Assistants are the live assistants (live.Manager).
type Assistants interface {
	// Ensure starts them unless they run.
	Ensure() error
	Has(operator string) bool
	Source(operator, source string) (front.Source, bool)
	// TurnTimeout is the longest a brain turn may take, 0 for the default.
	TurnTimeout(operator string) time.Duration
	Message(ctx context.Context, operator string, m front.Msg) (front.Output, error)
	// Send sends what a turn said whose Message returned front.ErrNotStored.
	Send(ctx context.Context, operator string, out front.Output) error
	// GiveTask gives the brain a task of an earlier turn, unless it has it.
	GiveTask(ctx context.Context, operator string, t front.Task) error
	// ShownLate tells the brain that these notes are on source only now, and
	// Reported that they are there, if it doesn't know it yet.
	ShownLate(operator, source string, notes ...string) error
	Reported(operator, source string, notes ...string) error
	// Withdraw closes the open questions of these notes without an answer.
	Withdraw(operator string, notes ...string) error
	// Sessions are the brain's jobs; false while there is no brain to ask.
	Sessions(operator string) ([]brain.SessionView, bool)
	Emit(it trace.Item)
}

// Config configures a Gateway.
type Config struct {
	DB *store.DB
	// App is the app's log.
	App *applog.Log
	// Files are the app's files; without them a delivery's files are lines of
	// its text.
	Files *appfiles.Files
	// Voice is speech to text for the app's voice messages and text to speech
	// for its spoken answers; without it, or with a side off, voice messages
	// get no transcript and answers are texts.
	Voice *voice.Holder
	// Workers are the brain's workers, asked at a start how those of the last
	// run ended, and now and then whether those of this run still go on; nil
	// without them.
	Workers Workers
	// LostWorkers is how often the open rows of workers are compared with
	// Workers, and how long one has to be over before its row is ended without
	// an item; a minute when zero (tests set it).
	LostWorkers time.Duration
	// HearLimit and SpeakLimit bound all of a transcript and of making a
	// spoken answer; 2 minutes when zero (tests set them).
	HearLimit, SpeakLimit time.Duration
	// LaterLimit is how long a voice message whose file can't be read for the
	// moment is tried again, from its first try; 10 minutes when zero (tests
	// set it).
	LaterLimit time.Duration
	// GroupIdle is how long a group waits for its next row, and GroupMax how
	// long in all; 30 seconds and 2 minutes when zero (tests set them).
	GroupIdle, GroupMax time.Duration
	// ConversationWait is how long an item of another channel waits for its
	// conversation to be stored; a minute when zero (tests set it).
	ConversationWait time.Duration
	// SlowFollow is how long a pass over the items of other channels can run
	// before FollowProblem says so; 30 seconds when zero (tests set it).
	SlowFollow time.Duration
	// HoldLimit is how long one progress can hold the next message, NoteLimit
	// how long a job's note can stay on its way, and JobLimit how long a job
	// of which nothing is heard is shown (longer with a long turn_timeout); 5
	// minutes, 30 minutes and 2 hours when zero (tests set them).
	HoldLimit, NoteLimit, JobLimit time.Duration
	// TalkEvery is how often a running talk is looked at; a minute when zero
	// (tests set it).
	TalkEvery time.Duration
	// Sorter asks the model that sorts and names talks (package talksort); with
	// nil every talk gets a topic of its own, with its first words as the title.
	Sorter talksort.Ask
	// SortLimit bounds one call to it, and SortWaits are the waits after the
	// first and the second failed one; a minute, 2 and 10 minutes when zero
	// (tests set them).
	SortLimit time.Duration
	SortWaits [2]time.Duration
	// Flush waits until the items emitted so far are written to DB.
	Flush func()
	Log   *slog.Logger
	// Retry is how long what couldn't be stored waits for its next try, and
	// Poll how often it looks whether an assistant is there; a minute and two
	// seconds when zero (tests set them).
	Retry, Poll time.Duration
}

// Gateway is the gateway of the channel ios for all operators.
type Gateway struct {
	cfg  Config
	log  *slog.Logger
	ctx  context.Context
	stop context.CancelFunc
	done sync.WaitGroup
	// decoding lets so few voice messages be decoded at once.
	decoding chan struct{}
	onDecode func() // runs while a voice message is decoded (tests)
	// onKeepWait runs before KeepVoice waits for the file, ready telling
	// whether it is there (tests).
	onKeepWait func(ready func() bool)
	// keepVoiceLimit is how long keeping a voice note may hold up its message.
	keepVoiceLimit time.Duration

	follower *follower

	mu         sync.Mutex
	assistants Assistants // nil until Start
	operators  map[string]*dispatcher
	closed     bool
	// unsorted counts the talks in a row that the model didn't sort, the last one
	// for whyUnsorted.
	unsorted    int
	whyUnsorted string
}

// New returns a Gateway. It takes deliveries at once, and gives the assistants
// the operators' messages from Start on.
func New(cfg Config) *Gateway {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Flush == nil {
		cfg.Flush = func() {}
	}
	if cfg.Retry == 0 {
		cfg.Retry = time.Minute
	}
	if cfg.LostWorkers == 0 {
		cfg.LostWorkers = time.Minute
	}
	if cfg.Poll == 0 {
		cfg.Poll = 2 * time.Second
	}
	if cfg.ConversationWait == 0 {
		cfg.ConversationWait = time.Minute
	}
	if cfg.SlowFollow == 0 {
		cfg.SlowFollow = slowFollow
	}
	if cfg.GroupIdle == 0 {
		cfg.GroupIdle = 30 * time.Second
	}
	if cfg.GroupMax == 0 {
		cfg.GroupMax = 2 * time.Minute
	}
	if cfg.HearLimit == 0 {
		cfg.HearLimit = hearLimit
	}
	if cfg.SpeakLimit == 0 {
		cfg.SpeakLimit = speakLimit
	}
	if cfg.LaterLimit == 0 {
		cfg.LaterLimit = laterLimit
	}
	if cfg.HoldLimit == 0 {
		cfg.HoldLimit = holdLimit
	}
	if cfg.NoteLimit == 0 {
		cfg.NoteLimit = noteLimit
	}
	if cfg.TalkEvery == 0 {
		cfg.TalkEvery = talkEvery
	}
	if cfg.SortLimit == 0 {
		cfg.SortLimit = sortLimit
	}
	if cfg.SortWaits == ([2]time.Duration{}) {
		cfg.SortWaits = sortWaits
	}
	if cfg.JobLimit == 0 {
		cfg.JobLimit = jobLimit
	}
	g := &Gateway{cfg: cfg, log: cfg.Log, operators: map[string]*dispatcher{}, decoding: make(chan struct{}, hearing), keepVoiceLimit: keepVoiceLimit}
	g.ctx, g.stop = context.WithCancel(context.Background())
	g.follower = newFollower(g)
	return g
}

// Start takes up what waits in the log. Every gateway is registered with a by
// then: for an operator who has sent something from the app it starts the
// assistants, if the setup has the app's source. When ctx ends, nothing more is
// given; Close waits for what is under way.
func (g *Gateway) Start(ctx context.Context, a Assistants) error {
	context.AfterFunc(ctx, g.stop)
	// Read before an assistant runs and changes them.
	stored, err := g.sessions(ctx)
	if err != nil {
		g.log.Warn("iosapp: the brain's sessions can't be read; none is closed in the app's log", "err", err)
		stored = nil
	}
	g.follower.start = &atStart{applog.Stamp(time.Now(), ""), stored}
	g.mu.Lock()
	g.assistants = a
	for _, o := range g.operators {
		g.run(o) // it was made for a delivery or a send before this
	}
	if !g.closed {
		g.done.Go(g.follower.run)
	}
	g.mu.Unlock()
	// Whoever has sent something first: their messages don't wait for a setup
	// that can be read. The others have at most news that a stop kept from the
	// app.
	senders, err := g.cfg.App.Senders(ctx)
	if err != nil {
		return err
	}
	for _, op := range senders { // also one the setup has lost
		g.start(op, true)
	}
	d, err := setup.FromResources(ctx, g.cfg.DB.Read())
	if err != nil {
		return err
	}
	for _, op := range d.Operators {
		g.start(op.ID, false)
	}
	return nil
}

// Wake sees to an operator's messages: a send was stored.
func (g *Gateway) Wake(operator string) { g.start(operator, true) }

// dispatcher returns the operator's dispatcher.
func (g *Gateway) dispatcher(operator string) *dispatcher { return g.start(operator, false) }

// start returns the operator's dispatcher. The first call makes it, and runs it
// once there are assistants. sends says that the operator has sent something
// from the app: only then does it start them.
func (g *Gateway) start(operator string, sends bool) *dispatcher {
	g.mu.Lock()
	defer g.mu.Unlock()
	o := g.operators[operator]
	if o == nil {
		o = &dispatcher{g: g, operator: operator, kick: make(chan struct{}, 1), begun: make(chan struct{}, 1),
			writing: make(chan struct{}, 1), tell: make(chan struct{}, 1),
			again: map[int64]time.Time{}, againName: map[int64]time.Time{}}
		o.sends.Store(sends)
		o.p = newProgress(o)
		g.operators[operator] = o
		g.run(o)
	}
	if sends {
		o.sends.Store(true)
	}
	return o
}

// run starts a dispatcher once there are assistants. g.mu is held.
func (g *Gateway) run(o *dispatcher) {
	if g.assistants == nil || g.closed || o.a != nil {
		return
	}
	o.a = g.assistants
	g.done.Go(o.run)
	g.done.Go(o.listen)
	g.done.Go(o.write)
	g.done.Go(o.p.follow)
	g.done.Go(o.watch)
}

// Close stops the dispatchers and waits for them. The assistants are stopped
// before it, which ends a turn under way.
func (g *Gateway) Close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
	g.stop()
	g.done.Wait()
}

// Channel is the app's channel.
func (g *Gateway) Channel() string { return front.ChannelApp }

// KeepsInbox says that the messages of the channel are the gateway's to give
// again after a restart (live.Inbox).
func (g *Gateway) KeepsInbox() {}

// Deliver stores a delivery in the operator's log. It never fails: one that
// can't be stored now is tried again until it can, or until a stop, after
// which the next start finds it in the items. It may run in the assistant's own
// loop that tells the brain's news, which a setup change waits for: nothing on
// its way asks the live assistants anything, and it waits no longer than
// front.StoreWait.
func (g *Gateway) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	g.dispatcher(op.ID).deliver(ctx, delivery{Delivery: d, turn: turn})
	return nil
}

// Items passes the live assistants' items on to next and sees in them when a
// turn with a message of the app begins, what progress there is, and when there
// is something for the follower to read.
func (g *Gateway) Items(next trace.Sink) trace.Sink { return tap{g, next} }

type tap struct {
	g    *Gateway
	next trace.Sink
}

func (t tap) Emit(it trace.Item) {
	t.g.saw(it)
	t.next.Emit(it)
	t.g.follower.saw(it)
}

func (t tap) EmitAll(items []trace.Item) (stored func(context.Context) error) {
	t.g.saw(items...) // together: a note's answers in two places are one batch
	return t.g.follower.sawAll(items, trace.EmitAll(t.next, items))
}

// saw takes items of one operator: they were emitted together.
func (g *Gateway) saw(items ...trace.Item) {
	if len(items) == 0 {
		return
	}
	g.mu.Lock()
	o := g.operators[items[0].Trace]
	g.mu.Unlock()
	if o == nil {
		return
	}
	for _, it := range items {
		if it.Type == "operator.message" || it.Type == "front.turn" {
			o.saw(it)
		}
	}
	o.p.items(items)
}

// saw notes that the turn with the message given last has begun: a front.turn
// in the span of its operator.message. A message without one is of a turn that
// never began. It must not block, a turn is under way.
func (o *dispatcher) saw(it trace.Item) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case it.Type == "operator.message":
		d, _ := it.Data.(map[string]any)
		if id, _ := d["id"].(string); id != "" && id == o.given {
			o.span = it.Span
		}
	case o.span != "" && it.Span == o.span:
		o.span = ""
		select {
		case o.begun <- struct{}{}:
		default:
		}
	}
}
