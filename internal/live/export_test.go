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
