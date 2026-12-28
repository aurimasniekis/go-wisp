package live

import (
	"context"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// Starting the assistants (docs/brain.md, "When the assistant can't start"):
// a start that fails (Docker isn't up yet, or hangs) is tried again after
// growing delays for as long as wisp runs, until a setup change builds the
// assistants anew. Passes and attempts take turns (build), so an operator
// never has two brains (a second assistant is only started beside one that runs
// without its brain); gen is the context of the current setup's, ended
// by the next setup change and by Close.
const (
	retryFirst = 3 * time.Second
	retryMax   = time.Minute
	// warnEvery is how often a start that keeps failing is logged as a
	// warning; the attempts between are logged at debug level.
	warnEvery = 10 * time.Minute
)

// starting is Problems' reason while an operator's first attempt runs.
const starting = "it is still starting"

// buildAll starts an assistant for every operator in d, and retries those
// that fail; it returns their errors by operator. The caller holds build.
func (m *Manager) buildAll(d setup.Data) (failed map[string]error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	gen := m.gen
	if gen.Err() != nil {
		gen, m.genStop = context.WithCancel(m.ctx)
		m.gen = gen
	}
	m.begin()
	m.building = true
	m.configured = d.Operators
	if !m.setupLoaded {
		m.setupLoaded = true
		close(m.setupRead)
	}
	before := time.Now()
	m.failed, m.warned = map[string]string{}, map[string]time.Time{}
	for _, o := range d.Operators {
		if _, ok := m.runs[o.ID]; !ok {
			m.failed[o.ID] = starting
		}
	}
	m.mu.Unlock()
	failed = map[string]error{}
	var stale []*run
	var late []string
	for _, o := range d.Operators {
		wasLate, discard, err := m.startOne(gen, d, o.ID)
		if discard != nil {
			stale = append(stale, discard)
		}
		if wasLate {
			late = append(late, o.ID)
		}
		if err != nil {
			failed[o.ID] = err
		}
	}
	m.mu.Lock()
	m.building = false
	m.registered = m.registered || len(m.runs) > 0
	// A change that ended this pass brings these.
	if gen.Err() != nil && m.underway > 1 {
		for _, o := range d.Operators {
			if m.runs[o.ID] == nil {
				m.replacing[o.ID] = true
			}
		}
	}
	m.end()
	if !m.closed && gen.Err() == nil {
		for id := range failed {
			m.warned[id] = m.cfg.Now() // the caller logs this failure
			m.retries.Add(1)
			go m.retry(gen, id)
		}
	}
	m.mu.Unlock()
	// Closed only now: what they still deliver must not wait for this pass.
	for _, r := range stale {
		m.closeRun(r)
	}
	if len(late) > 0 {
		m.goResume(func() { m.resume(m.ctx, late, before, false) })
	}
	return failed
}

// startOne starts one operator's assistant. An attempt that gen ended under
// records nothing; its assistant, if it got one, is returned to be closed.
// late says it started one that had failed to start before.
func (m *Manager) startOne(gen context.Context, d setup.Data, operator string) (late bool, discard *run, err error) {
	if err := gen.Err(); err != nil {
		return false, nil, nil //nolint:nilerr // replaced or shut down: not a failure
	}
	r, err := m.newRun(gen, d, operator, true)
	m.mu.Lock()
	defer m.mu.Unlock()
	if gen.Err() != nil {
		return false, r, nil
	}
	if err != nil {
		m.failed[operator] = err.Error()
		m.neverStarted[operator] = true
		return false, nil, err
	}
	m.register(operator, r)
	delete(m.failed, operator)
	delete(m.warned, operator)
	late = m.neverStarted[operator]
	delete(m.neverStarted, operator)
	return late, nil, nil
}

// retryFailed resumes the retries that a change ended and then left to a
// later one. The caller holds mu and build, and has ended gen.
func (m *Manager) retryFailed() {
	if m.closed {
		return
	}
	m.gen, m.genStop = context.WithCancel(m.ctx)
	for id := range m.failed {
		m.retries.Add(1)
		go m.retry(m.gen, id)
	}
}

// retryChange tries a setup change again, after growing delays, that was left
// because the setup couldn't be loaded; until it loads or gen ends.
func (m *Manager) retryChange(gen context.Context) {
	defer m.retries.Done()
	warned := m.cfg.Now() // the first failure is logged by the caller
	for delay := retryFirst; ; delay = min(2*delay, retryMax) {
		select {
		case <-gen.Done():
			return
		case <-m.cfg.After(delay):
		}
		if _, err := setup.Load(gen, m.cfg.DB); err != nil {
			if gen.Err() != nil {
				return
			}
			m.mu.Lock()
			m.setupErr = err.Error()
			m.mu.Unlock()
			if m.cfg.Now().Sub(warned) >= warnEvery {
				warned = m.cfg.Now()
				m.cfg.Log.Warn("live: the setup still doesn't load; trying again", "err", err)
			} else {
				m.cfg.Log.Debug("live: the setup still doesn't load; trying again", "err", err)
			}
			continue
		}
		m.mu.Lock()
		m.setupErr = ""
		if m.loadRetry == gen {
			m.loadRetry = nil // a later failure starts another
		}
		m.mu.Unlock()
		m.rebuildPutOff(m.ctx)
		return
	}
}

// retryFirstStart tries the first start again until the assistants are
// started, here or by Ensure, or the manager ends.
func (m *Manager) retryFirstStart() {
	defer m.retries.Done()
	warned := m.cfg.Now() // Ensure's caller logs the first failure
	for delay := retryFirst; ; delay = min(2*delay, retryMax) {
		select {
		case <-m.ctx.Done():
			return
		case <-m.cfg.After(delay):
		}
		m.startMu.Lock()
		done := m.started
		var err error
		if !done {
			err = m.ensure()
			done = m.started
		}
		m.startMu.Unlock()
		switch {
		case done:
			if err != nil {
				m.cfg.Log.Warn("live: start", "err", err)
			}
			return
		case m.ctx.Err() != nil:
			return
		case m.cfg.Now().Sub(warned) >= warnEvery:
			warned = m.cfg.Now()
			m.cfg.Log.Warn("live: the assistants still don't start; trying again", "err", err)
		default:
			m.cfg.Log.Debug("live: the assistants didn't start; trying again", "err", err)
		}
	}
}

// retry tries an operator's assistant again until it starts or gen ends.
func (m *Manager) retry(gen context.Context, operator string) {
	defer m.retries.Done()
	for delay := retryFirst; ; delay = min(2*delay, retryMax) {
		select {
		case <-gen.Done():
			return
		case <-m.cfg.After(delay):
		}
		if m.attempt(gen, operator) {
			return
		}
	}
}

// attempt is one retry; true ends them.
func (m *Manager) attempt(gen context.Context, operator string) (done bool) {
	m.build.Lock()
	var stale *run
	var late bool
	before := time.Now()
	d, err := setup.Load(gen, m.cfg.DB)
	if err == nil {
		late, stale, err = m.startOne(gen, d, operator)
	} else {
		err = fmt.Errorf("load the setup: %w", err)
	}
	// Before the unlock: the change that replaced it starts its own.
	if stale != nil {
		m.closeRun(stale)
	}
	m.build.Unlock()
	if gen.Err() != nil {
		return true
	}
	if err != nil {
		m.mu.Lock()
		now := m.cfg.Now()
		warn := now.Sub(m.warned[operator]) >= warnEvery
		if warn {
			m.warned[operator] = now
		}
		m.mu.Unlock()
		if warn {
			m.cfg.Log.Warn("live: the assistant still doesn't start; trying again", "operator", operator, "err", err)
		} else {
			m.cfg.Log.Debug("live: the assistant didn't start; trying again", "operator", operator, "err", err)
		}
		return false
	}
	m.cfg.Log.Info("live: the assistant started", "operator", operator)
	if m.cfg.Started != nil {
		m.cfg.Started()
	}
	if late {
		m.goResume(func() { m.resume(m.ctx, []string{operator}, before, false) })
	}
	return true
}

func (m *Manager) closeRun(r *run) {
	if err := r.close(); err != nil {
		m.cfg.Log.Warn("live: stop", "operator", r.a.Operator.ID, "err", err)
	}
}

// begin counts a pass or a setup change until end; the caller holds mu.
func (m *Manager) begin() {
	if m.underway == 0 {
		m.settled = make(chan struct{})
	}
	m.underway++
}

// end ends what begin counted; the caller holds mu.
func (m *Manager) end() {
	if m.underway--; m.underway == 0 {
		close(m.settled)
		m.settled = nil
		clear(m.replacing)
	}
}

// waitPass waits, holding mu, for the passes starting assistants and the setup
// changes replacing them, while ready says what the caller needs isn't there
// yet. A stop ends the wait.
func (m *Manager) waitPass(ready func() bool) {
	for m.settled != nil && !m.closed && m.ctx.Err() == nil && !ready() {
		settled := m.settled
		m.mu.Unlock()
		select {
		case <-settled:
		case <-m.ctx.Done():
		}
		m.mu.Lock()
	}
}
