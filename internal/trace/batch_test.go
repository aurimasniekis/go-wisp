package trace_test

import (
	"path/filepath"
	"slices"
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

// TestWrittenAgain: an item that tells what the brain already has is written
// again after its write failed: with the next item that can be written, in an
// idle sink by itself, and at Close. Other items are tried once, and nothing
// waits for the ones that are kept.
func TestWrittenAgain(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]func(sink *trace.DBSink, emit func(typ string)){
		"with the next item": func(sink *trace.DBSink, emit func(string)) {
			emit("next")
			for sink.Unwritten() {
				time.Sleep(time.Millisecond)
			}
		},
		"idle": func(sink *trace.DBSink, _ func(string)) {
			for end := time.Now().Add(20 * time.Second); sink.Unwritten() && time.Now().Before(end); {
				time.Sleep(10 * time.Millisecond)
			}
		},
		"at close": func(sink *trace.DBSink, _ func(string)) { sink.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			exec := func(q string) {
				if _, err := db.Write().ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
			types := func() (out []string) {
				items, err := trace.List(t.Context(), db, trace.Query{Trace: "op"})
				if err != nil {
					t.Fatal(err)
				}
				for _, it := range items {
					out = append(out, it.Type)
				}
				return out
			}
			sink := trace.NewDBSink(db, nil)
			emit := func(typ string) {
				sink.Emit(trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "op", Type: typ})
			}
			exec(`CREATE TRIGGER refuse BEFORE INSERT ON items BEGIN SELECT RAISE(ABORT, 'no'); END`)
			decides := []string{"brain.wake", "brain.turn", "brain.dropped", "brain.unrouted"}
			for _, typ := range slices.Concat([]string{"brain.note"}, decides) {
				emit(typ)
			}
			sink.Flush()
			if got := types(); len(got) != 0 || !sink.Unwritten() {
				t.Fatalf("items %v, unwritten %v", got, sink.Unwritten())
			}
			exec(`DROP TRIGGER refuse`)
			after(sink, emit)
			want := slices.Clone(decides)
			if name == "with the next item" {
				want = append(want, "next")
			}
			if got := types(); !slices.Equal(got, want) || sink.Unwritten() {
				t.Errorf("items %v, want %v; unwritten %v", got, want, sink.Unwritten())
			}
			if name != "at close" {
				sink.Close()
			}
		})
	}
}
