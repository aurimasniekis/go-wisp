package brainstate_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brainstate"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestStore(t *testing.T) {
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	s := brainstate.New(db, "me")
	s.Now = func() time.Time { return now }
	other := brainstate.New(db, "you")
	q := &brain.Question{Text: "Which Tom?", Expires: now.Add(time.Hour)}
	if err := s.Save(t.Context(), []brain.SessionView{
		{Thread: "b", Started: now.Add(-time.Minute), State: brain.StateWaiting, Question: q, ClaudeID: "c-b"},
		{Thread: "a", Started: now.Add(-2 * time.Minute), State: brain.StateDone},
	}); err != nil {
		t.Fatal(err)
	}
	if err := other.Save(t.Context(), []brain.SessionView{{Thread: "x", Started: now, State: brain.StateIdle}}); err != nil {
		t.Fatal(err)
	}
	// An update replaces the session.
	if err := s.Save(t.Context(), []brain.SessionView{{Thread: "b", Started: now.Add(-time.Minute), State: brain.StateIdle, ClaudeID: "c-b2"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Thread != "a" || got[1].Thread != "b" || got[1].ClaudeID != "c-b2" || got[1].Question != nil {
		t.Fatalf("loaded %+v", got)
	}
	// A week later the done session is pruned; the idle one stays.
	now = now.Add(brainstate.DefaultKeep + time.Hour)
	if got, _ = s.Load(t.Context()); len(got) != 1 || got[0].Thread != "b" {
		t.Fatalf("after keep: %+v", got)
	}
	if got, _ = other.Load(t.Context()); len(got) != 1 || got[0].Thread != "x" {
		t.Fatalf("the other operator's: %+v", got)
	}
}
