package live_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/live"
)

// An operator whose assistant failed to start is still one of the setup's.
func TestConfiguredWhileDown(t *testing.T) {
	set, _ := fakeDocker(t)
	set(dockerDown)
	m := live.New(live.Config{DB: startDB(t, "me"), Lookup: apiKey, Start: realStart(&script{}),
		After: func(time.Duration) <-chan time.Time { return nil }})
	t.Cleanup(func() { _ = m.Close() })
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("it started")
	}
	if ops := m.Configured(); len(ops) != 1 || ops[0].ID != "me" || !m.Down("me") {
		t.Errorf("configured %+v, down %v", ops, m.Down("me"))
	}
	if len(m.Operators()) != 0 {
		t.Errorf("running %+v", m.Operators())
	}
}
