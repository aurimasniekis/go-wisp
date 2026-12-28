package live

import (
	"context"
	"errors"
	"slices"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// taskQuery finds a task the brain was given: a turn began for its wake, the
// wake was dropped (the operator was told that it wasn't done, say), or it
// refused it. A new task is known by its job and message, another one by its
// words too: a turn can hand over several for one job. A new job that no
// session has was lost, whatever turn it began: the session couldn't be saved.
const taskQuery = `SELECT EXISTS (SELECT 1 FROM items w
		WHERE w.type = 'brain.wake' AND w.thread = ?1 AND w.thread <> '' AND +w.trace = ?2
		AND json_extract(w.data, '$.data.re') = ?3 AND (?4 OR json_extract(w.data, '$.text') = ?5)
		AND EXISTS (SELECT 1 FROM items t, json_each(t.data, '$.wakes') j
			WHERE (t.type = 'brain.dropped' OR t.type = 'brain.turn' AND NOT ?4) AND t.thread = w.thread AND t.thread <> '' AND j.value = json_extract(w.data, '$.id')))
	OR EXISTS (SELECT 1 FROM items u WHERE u.type = 'brain.unrouted' AND +u.trace = ?2
		AND json_extract(u.data, '$.wake.thread') = ?1 AND json_extract(u.data, '$.wake.data.re') = ?3
		AND json_extract(u.data, '$.wake.text') = ?5)`

// errUnwritten is GiveTask's error while the items it goes by aren't all there.
var errUnwritten = errors.New("live: what the brain already has isn't written yet")

// GiveTask gives the operator's brain a task of an earlier turn, which a
// restart may have kept from it; it does nothing when the brain has it. A task
// the brain refuses is lost, as it is in the turn itself. The error is Cut when
// there is no assistant to take it. The operator's turns wait for it, so it
// waits no longer than front.StoreWait for the database.
func (m *Manager) GiveTask(ctx context.Context, operator string, t front.Task) error {
	done := m.beginTurn()
	defer done()
	r, err := m.lockRun(operator)
	if err != nil {
		return &cutError{err: err}
	}
	defer r.turn.Unlock()
	ctx, cancel := context.WithTimeout(ctx, front.StoreWait)
	defer cancel()
	b := r.a.Brain()
	if b == nil {
		return noBrain(r)
	}
	// The sessions first: a wake that leaves them has its turn's item by then.
	for _, s := range b.Sessions() {
		if s.Thread != t.Thread {
			continue
		}
		if t.New || slices.ContainsFunc(s.Pending, func(w brain.Wake) bool { return w.Data["re"] == t.Re && w.Text == t.Text }) {
			return nil
		}
	}
	if err := m.flush(ctx); err != nil {
		return err
	}
	if m.cfg.Unwritten != nil && m.cfg.Unwritten() {
		return errUnwritten
	}
	var has bool
	if err := m.cfg.DB.Read().QueryRowContext(ctx, taskQuery, t.Thread, operator, t.Re, t.New, t.Text).Scan(&has); err != nil || has {
		return err
	}
	if m.cfg.Homes != nil {
		if err := m.cfg.Homes.Assign(ctx, operator, t); err != nil {
			return err
		}
	}
	if err := b.Task(t); err != nil {
		if m.ctx.Err() != nil {
			return &cutError{err: err}
		}
		m.cfg.Log.Warn("live: a task from before the restart", "operator", operator, "thread", t.Thread, "err", err)
	}
	return nil
}

// ShownLate tells the operator's brain that these notes have arrived on source
// only now (brain.Supervisor.ShownLate). The error is Cut when there is no
// assistant to tell, and ErrNoBrain while it runs without its brain.
func (m *Manager) ShownLate(operator, source string, notes ...string) error {
	return m.tellBrain(operator, func(b *brain.Supervisor) { b.ShownLate(source, notes...) })
}

// Reported tells the operator's brain that these notes are there on source, if
// it doesn't know it yet (brain.Supervisor.Reported). The error is as
// ShownLate's.
func (m *Manager) Reported(operator, source string, notes ...string) error {
	return m.tellBrain(operator, func(b *brain.Supervisor) { b.Reported(source, notes...) })
}

// Withdraw closes the open questions of these notes in the operator's brain
// without an answer (brain.Supervisor.Withdraw). The error is as ShownLate's.
func (m *Manager) Withdraw(operator string, notes ...string) error {
	return m.tellBrain(operator, func(b *brain.Supervisor) { b.Withdraw(notes...) })
}

// Sessions returns the jobs of the operator's brain; false when there is no
// assistant, or it runs without its brain.
func (m *Manager) Sessions(operator string) ([]brain.SessionView, bool) {
	r, err := m.get(operator)
	if err != nil {
		return nil, false
	}
	b := r.a.Brain()
	if b == nil {
		return nil, noBrain(r) == nil
	}
	return b.Sessions(), true
}

func (m *Manager) tellBrain(operator string, tell func(*brain.Supervisor)) error {
	r, err := m.get(operator)
	if err != nil {
		return &cutError{err: err}
	}
	b := r.a.Brain()
	if b == nil {
		return noBrain(r)
	}
	tell(b)
	return nil
}

// noBrain is the error for what r has no brain to take: none when the setup
// gives it none.
func noBrain(r *run) error {
	if r.a.BrainDown != nil {
		return ErrNoBrain
	}
	return nil
}
