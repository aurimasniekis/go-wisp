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

// SetGatewayWait bounds a resume's wait for gateways by d until restore is
// called.
func SetGatewayWait(d time.Duration) (restore func()) {
	old := gatewayWait
	gatewayWait = d
	return func() { gatewayWait = old }
}

// SetFirstWait makes d how long after a start news waits for Telegram, until
// restore is called.
func SetFirstWait(d time.Duration) (restore func()) {
	old := firstWait
	firstWait = d
	return func() { firstWait = old }
}

// Resumed returns once no resume is under way.
func (m *Manager) Resumed() {
	m.resuming.Lock()
	m.resuming.Unlock() //nolint:staticcheck // the wait is the point
}

// SetResumeWindow makes d how far back a resume looks, until restore is
// called.
func SetResumeWindow(d time.Duration) (restore func()) {
	old := resumeWindow
	resumeWindow = d
	return func() { resumeWindow = old }
}

// LockResume holds back every resume, as one under way does, until unlock.
func (m *Manager) LockResume() (unlock func()) {
	m.resuming.Lock()
	return m.resuming.Unlock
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

// OnLoading runs f before a change loads the setup it rebuilds from.
func (m *Manager) OnLoading(f func()) { m.loading = f }

// Changes counts the passes and setup changes under way.
func (m *Manager) Changes() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.underway
}

// OnFound runs f in handle once it has the assistant and before its turn.
func (m *Manager) OnFound(f func()) { m.found = f }
