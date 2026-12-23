// Package hub joins one operator's Front and brain. What the operator says
// goes through the Front; the tasks the Front hands over go to the brain;
// the brain's notes come back to the Front, a burst of them in one turn;
// and what every turn has to say goes to one Deliver function
// ("Joining the Front" in docs/brain.md).
package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// Config configures a Hub.
type Config struct {
	Front front.Config
	// Brain configures the brain. The hub sets OnNote, and Operator,
	// Location and Sink when they are empty, from the Front's.
	Brain brain.Config
	// Deliver receives the output of the turns the brain's notes cause.
	// The output of the operator's own turns is Handle's result. It is
	// called from Run's goroutine, one output at a time.
	Deliver func(front.Output)
	// NoteTurn, when set, is called as each turn for notes begins. The turn
	// runs under the context it returns, which a stop ends; done is called
	// once what the turn said has been delivered. A turn that is ended, or
	// would begin ended, leaves its notes unanswered: whoever runs the hub
	// gives them to a Front again.
	NoteTurn func(context.Context) (turn context.Context, done func())
	// Assign, when set, records where the answers of the tasks' jobs go, before
	// the brain gets the tasks. It must not ask the live assistants.
	Assign func(ctx context.Context, tasks ...front.Task) error
	Log    *slog.Logger
}

// Hub is one operator's Front and brain. Handle is safe for concurrent
// use.
type Hub struct {
	front    *front.Front
	brain    *brain.Supervisor
	deliver  func(front.Output)
	noteTurn func(context.Context) (context.Context, func())
	assign   func(context.Context, ...front.Task) error
	place    func(source string) string
	log      *slog.Logger

	mu     sync.Mutex
	notes  []front.Note
	busy   bool // a turn for notes is running
	gen    int  // counts changes to notes and busy
	change chan struct{}
	signal chan struct{}
}

// bump records a change for Quiet. h.mu is held.
func (h *Hub) bump() {
	h.gen++
	close(h.change)
	h.change = make(chan struct{})
}

// New returns a Hub. Run must run for the brain's timers and notes.
func New(cfg Config) (*Hub, error) {
	if cfg.Deliver == nil {
		return nil, errors.New("hub: no Deliver")
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.NoteTurn == nil {
		cfg.NoteTurn = func(ctx context.Context) (context.Context, func()) { return ctx, func() {} }
	}
	h := &Hub{deliver: cfg.Deliver, noteTurn: cfg.NoteTurn, assign: cfg.Assign, place: cfg.Front.Catalog.Place, log: cfg.Log, signal: make(chan struct{}, 1), change: make(chan struct{})}
	if cfg.Front.Advise == nil {
		// The brain's advisor helps a Front turn that is stuck too.
		cfg.Front.Advise = func(ctx context.Context, prompt, text string) (string, float64, error) {
			return h.brain.Consult(ctx, prompt, text)
		}
	}
	f, err := front.New(cfg.Front)
	if err != nil {
		return nil, err
	}
	b := cfg.Brain
	b.OnNote = h.note
	if b.Place == nil {
		b.Place = cfg.Front.Catalog.Place
	}
	if b.Operator == "" {
		b.Operator = cfg.Front.Operator.ID
	}
	if b.Location == nil {
		if b.Location, err = cfg.Front.Operator.Location(); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	if b.Sink == nil {
		b.Sink = cfg.Front.Sink
	}
	if h.brain, err = brain.New(b); err != nil {
		_ = f.Close()
		return nil, err
	}
	h.front = f
	return h, nil
}

// Brain is the hub's brain, for events, state changes, API wakes and its
// sessions.
func (h *Hub) Brain() *brain.Supervisor { return h.brain }

// Front returns the hub's Front.
func (h *Hub) Front() *front.Front { return h.front }

// Handle runs a Front turn for the operator's input and hands its tasks to
// the brain. A task the brain refuses is added to the output's problems. With
// front.ErrNotStored the tasks were not handed over.
func (h *Hub) Handle(ctx context.Context, in front.Input) (front.Output, error) {
	out, err := h.front.Handle(ctx, in)
	if errors.Is(err, front.ErrNotStored) {
		return out, err // nothing comes of the answer yet
	}
	// A gateway that keeps the message comes back with the answer: its tasks
	// wait for their homes, so that no job answers elsewhere.
	if aerr := h.homes(ctx, out.Tasks); aerr != nil {
		if slices.ContainsFunc(in.Msgs, func(m front.Msg) bool { return m.Kept }) {
			return out, errors.Join(fmt.Errorf("%w: %w", front.ErrNotStored, aerr), err)
		}
		out.Problems = append(out.Problems, aerr.Error())
	}
	h.shown(out) // notes given again come this way
	// The tasks of what was answered go to the brain even when the turn then
	// failed: the output carries their "On it." with the error. A turn that
	// was ended or never got a session answered nothing, so it has none.
	h.tasks(&out)
	return out, err
}

// homes records where the answers of the tasks go. Every channel's turns wait
// for it, so it waits front.StoreWait at most; a stop doesn't end it.
func (h *Hub) homes(ctx context.Context, tasks []front.Task) error {
	if h.assign == nil || len(tasks) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), front.StoreWait)
	defer cancel()
	if err := h.assign(ctx, tasks...); err != nil {
		h.log.Error("hub: record where the jobs' answers go", "err", err)
		return fmt.Errorf("where the answers go: %w", err)
	}
	return nil
}

func (h *Hub) tasks(out *front.Output) {
	for _, t := range out.Tasks {
		if err := h.brain.Task(t); err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("task for job %s: %v", t.Thread, err))
		}
	}
}

// note queues notes from the brain (a turn's, together) for the next Front
// turn.
func (h *Hub) note(ns ...front.Note) {
	h.mu.Lock()
	h.notes = append(h.notes, ns...)
	h.bump()
	h.mu.Unlock()
	select {
	case h.signal <- struct{}{}:
	default:
	}
}

// Run runs the brain's clock and passes its notes to the Front until ctx
// ends. Notes that arrive while a turn runs go together in the next one.
func (h *Hub) Run(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.brain.Run(ctx)
	}()
	defer func() { <-done }()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.signal:
		}
		if ctx.Err() != nil {
			return // both were ready
		}
		h.mu.Lock()
		notes := h.notes
		h.notes, h.busy = nil, len(notes) > 0
		h.mu.Unlock()
		if len(notes) == 0 {
			continue
		}
		h.tell(ctx, notes)
		h.mu.Lock()
		h.busy = false
		h.bump()
		h.mu.Unlock()
	}
}

// tell gives notes to the Front and delivers what it says.
func (h *Hub) tell(ctx context.Context, notes []front.Note) {
	turn, done := h.noteTurn(ctx)
	defer done()
	if turn.Err() != nil {
		return
	}
	out, err := h.front.Handle(turn, front.Input{Notes: notes})
	if err != nil {
		if turn.Err() != nil && len(out.Deliveries) == 0 {
			return
		}
		h.log.Error("hub: front turn for notes", "notes", len(notes), "err", err)
		out.Problems = append(out.Problems, fmt.Sprintf("front turn for %d notes: %v", len(notes), err))
	}
	h.shown(out)
	if err := h.homes(ctx, out.Tasks); err != nil {
		out.Problems = append(out.Problems, err.Error())
	}
	h.tasks(&out)
	h.deliver(out)
}

// shown tells the brain which notes the Front passed on in words: not one it
// left out, or of which only the files go out. It is told before they are
// delivered: an answer can't come sooner, and a call's delivery lasts until it
// has been spoken. Of a question asked in two places that isn't enough: each
// copy counts from when its gateway says that it arrived (front.Delivery.Seen).
// So does any question that goes to the iOS app, which can have it minutes later,
// once it is spoken.
func (h *Hub) shown(out front.Output) {
	var ids, twice []string
	for _, d := range out.Deliveries {
		if d.Note && strings.TrimSpace(d.Text) != "" {
			if h.place(d.Target) != front.ChannelApp {
				ids = append(ids, d.Re)
			}
			if d.Copy {
				twice = append(twice, d.Re)
			}
		}
	}
	if len(twice) > 0 {
		h.brain.Twice(twice...)
	}
	if len(ids) > 0 {
		h.brain.Shown(ids...)
	}
}

// Quiet waits until the brain has no turn running or queued and no note
// waits for or is in a Front turn, or ctx ends. It needs Run to be running.
func (h *Hub) Quiet(ctx context.Context) error {
	for {
		h.mu.Lock()
		gen := h.gen
		h.mu.Unlock()
		if err := h.brain.Quiet(ctx); err != nil {
			return err
		}
		h.mu.Lock()
		idle := len(h.notes) == 0 && !h.busy
		if idle && h.gen == gen {
			h.mu.Unlock()
			return nil
		}
		change := h.change
		h.mu.Unlock()
		if idle {
			continue // a note turn ended meanwhile: its tasks may have woken the brain
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-change:
		}
	}
}

// Close stops the brain's sessions and the Front's session.
func (h *Hub) Close() error {
	return errors.Join(h.brain.Close(), h.front.Close())
}
