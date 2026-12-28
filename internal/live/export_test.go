package live

import (
	"context"
	"testing"
	"time"
)

// SetTurnWait bounds the wait of Drain by d until the test ends. Like the other
// waits set here, set it before the manager starts: clean-ups run last first,
// so it is restored after the stop that waits for what reads it.
func SetTurnWait(t testing.TB, d time.Duration) {
	old := turnWait
	turnWait = d
	t.Cleanup(func() { turnWait = old })
}

// SetGatewayWait bounds a resume's wait for gateways by d until the test ends.
func SetGatewayWait(t testing.TB, d time.Duration) {
	old := gatewayWait
	gatewayWait = d
	t.Cleanup(func() { gatewayWait = old })
}

// SetFirstWait makes d how long after a start news waits for Telegram, until
// the test ends.
func SetFirstWait(t testing.TB, d time.Duration) {
	old := firstWait
	firstWait = d
	t.Cleanup(func() { firstWait = old })
}

// Resumed returns once no resume is under way.
func (m *Manager) Resumed() { m.resumes.Wait() }

// SetResumeWindow makes d how far back a resume looks, until the test ends.
func SetResumeWindow(t testing.TB, d time.Duration) {
	old := resumeWindow
	resumeWindow = d
	t.Cleanup(func() { resumeWindow = old })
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
