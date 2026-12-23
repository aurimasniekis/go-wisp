package trace_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestEmitAll: a batch is written whole or not at all; its error is told, and
// a second try writes what the first couldn't, once.
func TestEmitAll(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sink := trace.NewDBSink(db, nil)
	item := func(typ string) trace.Item {
		return trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "op", Type: typ}
	}
	count := func() int {
		items, err := trace.List(t.Context(), db, trace.Query{Trace: "op"})
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	exec := func(q string) {
		if _, err := db.Write().ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := trace.EmitAll(sink, []trace.Item{item("a"), item("b")})(t.Context()); err != nil || count() != 2 {
		t.Fatalf("%d items, %v", count(), err)
	}
	exec(`CREATE TRIGGER refuse BEFORE INSERT ON items WHEN NEW.type = 'bad' BEGIN SELECT RAISE(ABORT, 'no'); END`)
	stored := trace.EmitAll(sink, []trace.Item{item("c"), item("bad")})
	for range 2 {
		if err := stored(t.Context()); err == nil || count() != 2 {
			t.Fatalf("a failing batch: %d items, %v", count(), err)
		}
	}
	exec(`DROP TRIGGER refuse`)
	for range 2 {
		if err := stored(t.Context()); err != nil || count() != 4 {
			t.Fatalf("tried again: %d items, %v", count(), err)
		}
	}
	// What an answer says as wisp exits is written by whoever asks for it.
	sink.Close()
	if err := trace.EmitAll(sink, []trace.Item{item("late")})(t.Context()); err == nil && count() != 5 {
		t.Errorf("after Close: %d items and no error", count())
	}
}
