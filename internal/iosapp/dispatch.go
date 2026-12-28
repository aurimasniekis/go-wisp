package iosapp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// notReached is the line for a message no turn will answer.
const notReached = "That did not reach the assistant."

// dispatcher sees to one operator's messages. Its goroutine is the only one
// that gives them to the assistant.
type dispatcher struct {
	g        *Gateway
	operator string
	a        Assistants
	kick     chan struct{} // a delivery waits to be stored
	writing  chan struct{} // held by who stores what waits
	tell     chan struct{} // reports has one more

	// The goroutine's own.
	deliveriesClosed bool // the gaps the last stop left, see close.go
	tasksClosed      bool
	ensured          bool
	// owed are the messages, done by now, whose tasks wait for the brain. A
	// restart forgets them and finds them with the others in the items.
	owed []string
	// gapsFrom is the item id from which on the start looks for tasks the brain
	// doesn't have, kept from its first look: a brain that is away for a day
	// loses none.
	gapsFrom string
	// kept are the tasks a look found that the brain isn't known to have yet,
	// and keptFor the message they were looked for: see giveKept. Nil is no look.
	kept    []answer
	keptFor string
	// unwritten is what a turn answered whose items could not be written, so
	// that nothing has come of it yet.
	unwritten *front.Output
	// settled says that the gaps are closed and no task waits for the brain.
	settled atomic.Bool
	// sends says that the operator has sent something from the app.
	sends atomic.Bool
	// again and againName are when the model is asked next about a talk and a
	// topic's title; the talk watcher's own.
	again, againName map[int64]time.Time

	begun chan struct{}
	p     *progress

	mu sync.Mutex
	// given is the Front's id of the message it was given last, and span its
	// turn's until that begins.
	given, span string
	// waiting are deliveries that aren't stored yet, in order.
	waiting []delivery
	// reports are questions that the brain is to be told are in the app: a stop or
	// a setup change may have kept it from it.
	reports []shown
}

// forever is a wait only a change ends, and now is none.
const (
	forever time.Duration = -1
	now     time.Duration = 0
)

func (o *dispatcher) run() {
	for o.g.ctx.Err() == nil {
		changed := o.g.cfg.App.Changed(o.operator) // before the look, so that nothing falls in between
		wait, err := o.step()
		o.settled.Store(o.deliveriesClosed && o.tasksClosed && len(o.owed) == 0)
		if err != nil {
			o.g.log.Warn("iosapp: trying again", "operator", o.operator, "in", o.g.cfg.Retry, "err", err)
			wait, changed = o.g.cfg.Retry, nil // its own changes would end the wait
		}
		if wait == now {
			continue
		}
		var timer <-chan time.Time
		if wait != forever {
			timer = time.After(wait)
		}
		select {
		case <-o.g.ctx.Done():
		case <-changed:
		case <-o.tell:
		case <-timer:
		}
	}
}

// step does the next thing there is to do, and says how long to wait before
// the one after it. An error is tried again after Config.Retry. What it writes
// is not cut by a stop.
func (o *dispatcher) step() (time.Duration, error) {
	ctx := context.Background()
	// The gaps of the last run first, before the app gets anything new.
	if !o.deliveriesClosed {
		o.writing <- struct{}{} // a spoken answer isn't made twice at once
		err := o.closeDeliveries(ctx)
		<-o.writing
		if err != nil {
			return 0, err
		}
		o.deliveriesClosed = true
	}
	if o.unwritten != nil {
		if err := o.unwritten.Stored(ctx); err != nil {
			return 0, err
		}
		// What goes elsewhere too. The row is still open: finish finds the
		// answer, stores what is missing of it and gives its tasks.
		if err := o.a.Send(ctx, o.operator, *o.unwritten); err != nil {
			return o.unlessCut(err)
		}
		o.unwritten = nil
	}
	if err := o.storeWaiting(ctx); err != nil {
		return 0, err
	}
	heads, err := o.g.cfg.App.Open(ctx, o.operator)
	if err != nil {
		return 0, err
	}
	o.mu.Lock()
	reports := o.reports
	o.mu.Unlock()
	if len(heads) == 0 && len(reports) == 0 && (o.tasksClosed && len(o.owed) == 0 || !o.sends.Load()) {
		return forever, o.withdraw(ctx)
	}
	// The oldest message of each chat, oldest first. One that has to wait holds up
	// only its own chat.
	next, waits := []applog.Row(nil), forever
	for _, head := range heads {
		rows, more, err := o.batch(ctx, head.Row) // more: a group waits for more rows
		if err != nil {
			return 0, err
		}
		pending := rows[0].Transcript == applog.TranscriptPending
		switch {
		// A voice message without words has had its turn here: it gets a line.
		case rows[0].Transcript == applog.TranscriptFailed:
			return now, o.unheard(ctx, rows[0])
		case head.Age > giveUpAfter && pending:
			return now, o.change(ctx, rows, func(r *applog.Row) {
				r.Transcript, r.TranscriptReason = applog.TranscriptFailed, applog.ReasonUnavailable
			})
		case head.Age > giveUpAfter:
			return now, o.expire(ctx, rows)
		case more > 0: // a new row ends the wait too
			waits = sooner(waits, more)
		case pending: // its transcript ends the wait, or giveUpAfter does
			waits = sooner(waits, giveUpAfter-head.Age+time.Millisecond)
		case next == nil:
			next = rows
		}
	}
	there, err := o.assistant(ctx)
	if err != nil {
		return 0, err
	}
	if !there {
		return o.g.cfg.Poll, nil
	}
	// What a brain that is away has to get is kept for later, and the messages
	// go on.
	away := false
	// Before any words of the operator that could be taken for the answer.
	for _, s := range reports {
		tell := o.a.Reported
		if s.late {
			tell = o.a.ShownLate
		}
		if err := tell(o.operator, s.place, s.note); errors.Is(err, live.ErrNoBrain) {
			away = true
			break
		} else if err != nil {
			return o.unlessCut(err)
		}
		o.mu.Lock() // the writer may have added more
		o.reports = o.reports[1:]
		o.mu.Unlock()
	}
	if !away && len(reports) > 0 {
		return now, nil
	}
	// And before those: no "yes" of theirs may answer what they deleted.
	if err := o.withdraw(ctx); err != nil {
		return o.unlessCut(err)
	}
	if !away && (!o.tasksClosed || len(o.owed) > 0) {
		switch err := o.giveTasks(ctx); {
		case errors.Is(err, live.ErrNoBrain):
			away = true
		case err != nil:
			return o.unlessCut(err)
		default:
			return now, nil
		}
	}
	if next != nil {
		return o.finish(ctx, next)
	}
	if away { // the brain is looked for again
		waits = sooner(waits, o.g.cfg.Poll)
	}
	return waits, nil
}

// withdraw closes the open questions that only the app showed and whose rows are
// gone, deleted with a topic: nobody can see them any more. A stop loses nothing,
// as each step looks. Without its brain there is nothing to close yet.
func (o *dispatcher) withdraw(ctx context.Context) error {
	sessions, _ := o.a.Sessions(o.operator)
	notes, err := o.g.Unseen(ctx, o.operator, sessions)
	if err != nil || len(notes) == 0 {
		return err
	}
	if err := o.a.Withdraw(o.operator, notes...); err != nil && !errors.Is(err, live.ErrNoBrain) {
		return err
	}
	return nil
}

// sooner is the shorter of two waits.
func sooner(a, b time.Duration) time.Duration {
	if a == forever || b != forever && b < a {
		return b
	}
	return a
}

// giveTasks gives the brain what it doesn't have of the last day's tasks, once,
// and then those of the messages that are owed.
func (o *dispatcher) giveTasks(ctx context.Context) error {
	if !o.tasksClosed {
		if o.gapsFrom == "" {
			from, err := o.lookFrom(ctx)
			if err != nil {
				return err
			}
			o.gapsFrom = from
		}
		if err := o.giveKept(ctx, "", o.gapsFrom); err != nil {
			return err
		}
		o.tasksClosed = true
	}
	for len(o.owed) > 0 {
		// All there is of it, however long the brain was away.
		if err := o.giveKept(ctx, o.owed[0], ""); err != nil {
			return err
		}
		o.owed = o.owed[1:]
	}
	return nil
}

// unlessCut is an error as step's result: a missing assistant is waited for.
func (o *dispatcher) unlessCut(err error) (time.Duration, error) {
	if live.Cut(err) {
		return o.g.cfg.Poll, nil
	}
	return 0, err
}

// assistant says whether the operator has an assistant that knows the app. It
// starts them, once: from then on they are tried again by themselves.
func (o *dispatcher) assistant(ctx context.Context) (bool, error) {
	if !o.ensured {
		has, err := setup.HasApp(ctx, o.g.cfg.DB.Read())
		if err != nil || !has {
			if err == nil {
				o.p.assistant(false)
			}
			return false, err
		}
		o.ensured = true
		if err := o.a.Ensure(); err != nil {
			o.g.log.Warn("iosapp: start the assistants", "err", err)
		}
	}
	there := o.a.Has(o.operator)
	if there {
		src, ok := o.a.Source(o.operator, front.SourceApp)
		there = ok && src.Channel == front.ChannelApp
	}
	o.p.assistant(there)
	return there, nil
}

// finish brings the rows of a message to their end, or a step nearer to it.
func (o *dispatcher) finish(ctx context.Context, rows []applog.Row) (time.Duration, error) {
	row := rows[0]
	answered, named, err := o.answered(ctx, row, lookBack())
	if err != nil {
		return 0, err
	}
	switch {
	case answered: // it had its turn: what is missing of the answer comes now
		if err := o.storeAll(ctx, named); err != nil {
			return 0, err
		}
		if err := o.closeTasks(ctx, row.Ref, lookBack()); err != nil {
			if !errors.Is(err, live.ErrNoBrain) {
				return o.unlessCut(err)
			}
			o.owed = append(o.owed, row.Ref) // it is answered all the same
		}
		return now, o.state(ctx, rows, applog.StateDone)
	case tries(rows) >= maxTries:
		return now, o.fail(ctx, rows)
	}
	return o.give(ctx, rows)
}

// lookBack is the item id from which on the answers of a message that is still
// given can be. None is older than its message, which is given for giveUpAfter;
// the hour is for a clock set back.
func lookBack() string { return trace.NewID(time.Now().Add(-giveUpAfter - time.Hour)) }

// tries is how often the Front was given a message.
func tries(rows []applog.Row) (n int) {
	for _, r := range rows {
		n = max(n, r.Tries)
	}
	return n
}

// answered says whether a message had its turn, with what the items from the id
// from on still have of the answer. conversations.keep doesn't matter here: the
// message is still there. A row that answers it counts when its items are gone.
func (o *dispatcher) answered(ctx context.Context, row applog.Row, from string) (bool, []answer, error) {
	yes, err := o.g.cfg.App.Answered(ctx, o.operator, row.Ref)
	if err != nil {
		return false, nil, err
	}
	as, err := o.answersFrom(ctx, row.Ref, from)
	return yes || len(as) > 0, as, err
}

// give gives the Front a message. The try counts from before that, so that one
// that takes wisp down with it doesn't come back for ever.
func (o *dispatcher) give(ctx context.Context, rows []applog.Row) (time.Duration, error) {
	row := rows[0]
	msg, err := o.message(ctx, rows)
	if err != nil {
		return 0, err
	}
	if row.Chat != applog.QuickChat {
		// A topic made without a title is named by its first words at once.
		if err := o.g.cfg.App.FirstTitle(ctx, o.operator, row.Chat, firstWords(row)); err != nil {
			o.g.log.Warn("iosapp: title a topic", "operator", o.operator, "err", err)
		}
	}
	msg.Context = o.context(ctx, row)
	if o.g.ctx.Err() != nil {
		return forever, nil //nolint:nilerr // stopping: not a failure
	}
	if err := o.count(ctx, rows, +1); err != nil {
		return 0, err
	}
	o.mu.Lock()
	o.given, o.span = row.Ref, ""
	o.mu.Unlock()
	select {
	case <-o.begun: // a late one of the turn before
	default:
	}
	o.p.phase("") // it may wait for another turn
	var out front.Output
	over := make(chan struct{})
	go func() {
		defer close(over)
		out, err = o.a.Message(ctx, o.operator, msg)
	}()
	for running := true; running; {
		select {
		case <-o.begun:
			o.p.phase(row.Ref)
			if err := o.state(ctx, rows, applog.StateTaken); err != nil {
				o.g.log.Warn("iosapp: mark a message taken", "operator", o.operator, "err", err)
			}
		case <-over:
			running = false
		}
	}
	switch {
	case live.Cut(err):
		o.p.phase("")
		return o.g.cfg.Poll, o.count(ctx, rows, 0)
	case errors.Is(err, front.ErrNotStored):
		o.unwritten = &out
		return 0, err
	case err != nil && out.Stored == nil: // not even the Front's own line
		if there, aerr := o.assistant(ctx); aerr == nil && !there {
			// A setup change took the app's source, or the assistant.
			o.p.phase("")
			return o.g.cfg.Poll, o.count(ctx, rows, 0)
		}
		o.g.log.Warn("iosapp: a turn without an answer", "operator", o.operator, "err", err)
		return now, o.fail(ctx, rows)
	}
	// What of the answer couldn't be stored comes before done.
	if err := o.storeWaiting(ctx); err != nil {
		return 0, err
	}
	return now, o.state(ctx, rows, applog.StateDone)
}

// replying tells the Front what a message is a reply to.
func (o *dispatcher) replying(ctx context.Context, m front.Msg, replyTo int64) (front.Msg, error) {
	if replyTo == 0 {
		return m, nil
	}
	named, err := o.g.cfg.App.Row(ctx, o.operator, replyTo)
	if err != nil && !errors.Is(err, applog.ErrNoRow) {
		return m, err
	}
	// The brain's note that the named row carried, or the message it answered:
	// an id that is no note's answers no question.
	m.ReplyTo, m.Quoted = named.Re, named.Text
	if m.Quoted == "" && named.File != "" { // a file without a caption
		f, err := o.g.cfg.App.File(ctx, o.operator, named.File)
		if err != nil {
			return m, err
		}
		m.Quoted = fileLine(f)
	}
	if m.ReplyTo == "" {
		m.ReplyTo = "app-row-" + strconv.FormatInt(replyTo, 10)
	}
	return m, nil
}

// count counts the try of a message, or with by 0 takes it back: rows are as
// they were before it was counted. From the first try on they share the Front's
// id.
func (o *dispatcher) count(ctx context.Context, rows []applog.Row, by int) error {
	n := tries(rows) + by
	return o.change(ctx, rows, func(r *applog.Row) { r.Tries, r.Ref = n, rows[0].Ref })
}

// rank orders the states: one only ever moves forward.
var rank = map[string]int{applog.StateQueued: 0, applog.StateTaken: 1, applog.StateDone: 2, applog.StateFailed: 2}

func (o *dispatcher) state(ctx context.Context, rows []applog.Row, state string) error {
	return o.change(ctx, rows, func(r *applog.Row) {
		if rank[state] > rank[r.State] {
			r.State = state
		}
	})
}

// change changes the rows of a message together.
func (o *dispatcher) change(ctx context.Context, rows []applog.Row, fn func(*applog.Row)) error {
	return o.g.cfg.App.Write(ctx, o.operator, func(tx *applog.Tx) error {
		for _, r := range rows {
			if err := tx.Change(r.ID, fn); err != nil {
				return err
			}
		}
		return nil
	})
}

// expire ends a row that is too old to be given. One that had its turn has not
// failed, however long ago that was and also when it said nothing: what is
// missing of the answer is stored. Its tasks are given only as far back as a
// start looks (closeTasks).
func (o *dispatcher) expire(ctx context.Context, rows []applog.Row) error {
	answered, as, err := o.answered(ctx, rows[0], "")
	if err != nil {
		return err
	}
	if !answered {
		return o.fail(ctx, rows)
	}
	if err := o.storeAll(ctx, as); err != nil {
		return err
	}
	return o.state(ctx, rows, applog.StateDone)
}

// fail ends a message no turn will answer, and says so in the chat.
func (o *dispatcher) fail(ctx context.Context, rows []applog.Row) error {
	return o.giveLine(ctx, rows, notReached)
}

// giveLine fails the rows of a message and says why in the chat, which ends the
// message's progress.
func (o *dispatcher) giveLine(ctx context.Context, rows []applog.Row, line string) error {
	row := rows[0]
	ending := o.p.claim(row.Ref, "")
	err := o.g.cfg.App.Write(ctx, o.operator, func(tx *applog.Tx) error {
		for _, r := range rows {
			if err := tx.Change(r.ID, func(r *applog.Row) { r.State = applog.StateFailed }); err != nil {
				return fmt.Errorf("fail row %d: %w", r.ID, err)
			}
		}
		_, err := tx.Insert(applog.Row{Chat: row.Chat, Talk: row.Talk, From: applog.FromSystem, ReplyTo: row.ID, Text: line, Format: "plain", Progress: ending})
		return err
	})
	o.p.settle(ending, "", err == nil)
	return err
}
