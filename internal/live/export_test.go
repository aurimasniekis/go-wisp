package live

import "context"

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
