package live

import (
	"context"
	"time"
)

// SetTurnWait bounds the wait of Drain by d until restore is called.
func SetTurnWait(d time.Duration) (restore func()) {
	old := turnWait
	turnWait = d
	return func() { turnWait = old }
}

// LockBuild makes the caller the one starting assistants, until it unlocks.
func (m *Manager) LockBuild() (unlock func()) {
	m.build.Lock()
	return m.build.Unlock
}

// Gen is the context of the current setup's starts.
func (m *Manager) Gen() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gen
}

// OnSetupLoaded runs f in Start once the setup is loaded and before there is
// anything a change could rebuild.
func (m *Manager) OnSetupLoaded(f func()) { m.loaded = f }

// OnFound runs f in handle once it has the assistant and before its turn.
func (m *Manager) OnFound(f func()) { m.found = f }
