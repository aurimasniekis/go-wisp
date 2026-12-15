// Package pulsefeed follows an operator's Pulse over NATS and feeds its events
// and state changes to the operator's assistant (docs/brain.md, "Pulse").
//
// It connects with the operator's Pulse client credentials, subscribes to the
// events (live, from when it connected), and reads each state's latest change
// event (evt.pulse.state.changed.<name>) to start from the current values.
// State changes are verified with pulsed's signing keys; a revision older
// than the one already applied is skipped, so a live change and the starting
// read can't undo each other. A lost connection is retried with a growing
// pause.
package pulsefeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Defaults.
const (
	DefaultSubject = "evt.>"
	// StatePrefix starts the subject of a state change event.
	StatePrefix = "evt.pulse.state.changed."
)

// Retry bounds the pause before connecting again.
var (
	retryMin = time.Second
	retryMax = time.Minute
)

// Target receives what the feed reads: an assistant.
type Target interface {
	// SeedState sets a state's value without it counting as a change.
	SeedState(ctx context.Context, name string, value any, at time.Time) error
	State(ctx context.Context, name string, value any, at time.Time) error
	Event(ctx context.Context, id, subject string, data map[string]any, at time.Time) error
}

// Change is a state change event's payload (Pulse's pulse.state.changed.v1).
type Change struct {
	Name      string          `json:"name"`
	Active    bool            `json:"active"`
	Value     json.RawMessage `json:"value"`
	ChangedAt time.Time       `json:"changed_at"`
	Revision  uint64          `json:"revision"`
}

// Event is one event the source delivers. A state change event carries its
// payload as Change too.
type Event struct {
	ID      string
	Subject string
	Data    []byte
	At      time.Time
	Change  *Change
}

// Source is Pulse, connected.
type Source interface {
	// Follow delivers the events on subject published from now on, in
	// order, until ctx ends or the source fails; state change events only
	// once verified. It returns when it stops.
	Follow(ctx context.Context, subject string, fn func(Event)) error
	// States returns each state's latest change, verified.
	States(ctx context.Context) ([]Change, error)
	// Connected reports whether the connection is up now.
	Connected() bool
	Close()
}

// Config configures a Feed.
type Config struct {
	// Connect opens the source (see Connect).
	Connect func(ctx context.Context) (Source, error)
	Target  Target
	Subject string
	Now     func() time.Time
	Log     *slog.Logger
}

// Status is what the feed has done, for the console.
type Status struct {
	Subject   string    `json:"subject"`
	Connected bool      `json:"connected"`
	Error     string    `json:"error,omitempty"`
	Events    int       `json:"events"`
	States    int       `json:"states"`
	LastRead  time.Time `json:"last_read,omitzero"`
}

// Feed follows Pulse. Create it with New and call Run.
type Feed struct {
	cfg Config

	mu   sync.Mutex
	st   Status
	src  Source
	revs map[string]uint64 // state name -> last applied revision
}

// New returns a Feed.
func New(cfg Config) *Feed {
	if cfg.Subject == "" {
		cfg.Subject = DefaultSubject
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Feed{cfg: cfg, st: Status{Subject: cfg.Subject}, revs: map[string]uint64{}}
}

// Status returns what the feed has done so far.
func (f *Feed) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.st
	if f.src != nil {
		st.Connected = f.src.Connected()
	}
	return st
}

// Run follows Pulse until ctx ends, connecting again after a failure. A
// failure is logged when its error changes.
func (f *Feed) Run(ctx context.Context) {
	last, pause := "", retryMin
	for {
		start := f.cfg.Now()
		err := f.session(ctx)
		if ctx.Err() != nil {
			return
		}
		msg := "stopped"
		if err != nil {
			msg = err.Error()
		}
		f.mu.Lock()
		f.st.Error = msg
		f.mu.Unlock()
		if msg != last {
			f.cfg.Log.Warn("pulse feed: disconnected", "subject", f.cfg.Subject, "err", msg)
			last = msg
		}
		if f.cfg.Now().Sub(start) > retryMax {
			pause = retryMin // it ran a while: a fresh failure
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, retryMax)
	}
}

// session connects, follows the events and reads the states, until the
// source stops or ctx ends.
func (f *Feed) session(ctx context.Context) error {
	src, err := f.cfg.Connect(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	f.mu.Lock()
	f.src = src
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.src = nil
		f.mu.Unlock()
		src.Close()
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Follow first, so nothing between the states read and the
	// subscription is lost; what arrives meanwhile waits in order.
	queue := make(chan Event, 1024)
	followed := make(chan error, 1)
	go func() {
		followed <- src.Follow(ctx, f.cfg.Subject, func(e Event) {
			select {
			case queue <- e:
			case <-ctx.Done():
			}
		})
	}()
	changes, err := src.States(ctx)
	if err != nil {
		return fmt.Errorf("states: %w", err)
	}
	var errs []error
	for _, c := range changes {
		errs = append(errs, f.apply(ctx, c, true))
	}
	if err := errors.Join(errs...); err != nil {
		f.cfg.Log.Warn("pulse feed: starting states", "err", err)
	}
	f.cfg.Log.Info("pulse feed: following", "subject", f.cfg.Subject, "states", len(changes))
	f.mu.Lock()
	f.st.Error, f.st.LastRead = "", f.cfg.Now()
	f.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-followed:
			return err
		case e := <-queue:
			if err := f.Handle(ctx, e); err != nil {
				f.cfg.Log.Warn("pulse feed: event", "subject", e.Subject, "err", err)
			}
		}
	}
}

// Handle passes one event on: a state change as a state (when newer than
// the last applied), and every event as an event.
func (f *Feed) Handle(ctx context.Context, e Event) error {
	var errs []error
	if e.Change != nil {
		errs = append(errs, f.apply(ctx, *e.Change, false))
	}
	errs = append(errs, f.cfg.Target.Event(ctx, e.ID, e.Subject, data(e.Data), e.At))
	f.mu.Lock()
	f.st.Events++
	f.st.LastRead = f.cfg.Now()
	f.mu.Unlock()
	return errors.Join(errs...)
}

// apply sets a state from its change, unless an equal or newer revision was
// applied already. seed sets it without counting as a change.
func (f *Feed) apply(ctx context.Context, c Change, seed bool) error {
	f.mu.Lock()
	if last, ok := f.revs[c.Name]; ok && c.Revision <= last {
		f.mu.Unlock()
		return nil
	}
	f.revs[c.Name] = c.Revision
	if !seed {
		f.st.States++
	}
	f.mu.Unlock()
	at := c.ChangedAt
	if at.IsZero() {
		at = f.cfg.Now()
	}
	v := value(c.Value)
	if seed {
		return f.cfg.Target.SeedState(ctx, c.Name, v, at)
	}
	return f.cfg.Target.State(ctx, c.Name, v, at)
}

// StateName is the state a state change subject is about, or "".
func StateName(subject string) string {
	name, ok := strings.CutPrefix(subject, StatePrefix)
	if !ok {
		return ""
	}
	return name
}

// value decodes a state's JSON value.
func value(raw json.RawMessage) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

// data decodes an event's payload: an object, an object encoded in a
// string, or anything else under "raw".
func data(raw []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		return m
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if json.Unmarshal([]byte(s), &m) == nil {
			return m
		}
		if s == "" {
			return nil
		}
		return map[string]any{"raw": s}
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return map[string]any{"raw": string(raw)}
}
