package live_test

import (
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func TestMissed(t *testing.T) {
	db := startDB(t, "me")
	put := func(ago time.Duration, typ string, data map[string]any) {
		t.Helper()
		at := time.Now().Add(-ago)
		if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "telegram", Type: typ, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	ignored := func(ago time.Duration, user, id int) {
		put(ago, "telegram.ignored", map[string]any{"user": user, "message": id})
	}
	ignored(25*time.Hour, 1001, 10)
	ignored(time.Hour, 1001, 11)
	ignored(time.Hour, 1001, 12)
	ignored(time.Hour, 7, 13)
	put(time.Hour, "telegram.ignored", map[string]any{"user": 1001, "kind": "call"})
	put(time.Minute, "telegram.missed", map[string]any{"user": 1001, "message": 11})
	got, err := live.New(live.Config{DB: db}).Missed(t.Context(), 1001)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []int64{12}) {
		t.Errorf("missed %v", got)
	}
}

// The gateway asks whether the setup is loaded, and waits for what a stop cut
// to be given again.
func TestReadyAndFirstResume(t *testing.T) {
	m := live.New(live.Config{DB: startDB(t, "me"), Start: idleStart})
	defer m.Close()
	if m.Ready() {
		t.Error("ready before a start")
	}
	select {
	case <-m.FirstResume():
		t.Error("resumed before a start")
	default:
	}
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !m.Ready() {
		t.Error("not ready")
	}
	within(t, "the resume", func() { <-m.FirstResume() })
}
