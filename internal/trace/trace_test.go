package trace_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// What is emitted as wisp exits, after the sink is closed, is dropped.
func TestEmitAfterClose(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sink := trace.NewDBSink(db, nil)
	sink.Close()
	sink.Emit(trace.Item{ID: trace.NewID(time.Now()), Trace: "op", Type: "x"})
	items, err := trace.List(t.Context(), db, trace.Query{})
	if err != nil || len(items) != 0 {
		t.Errorf("items %v, err %v", items, err)
	}
}

func TestDBSinkRoundTrip(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sink := trace.NewDBSink(db, nil)
	at := time.UnixMilli(1_765_000_000_000)
	first := trace.NewID(at)
	sink.Emit(trace.Item{ID: first, TS: at, Trace: "op", Actor: trace.Actor{Kind: trace.ActorOperator}, Type: "operator.message",
		Source: "web_chat", Data: map[string]string{"text": "hi"}})
	sink.Emit(trace.Item{ID: trace.NewID(at), TS: at, Trace: "op", Span: "s1", CausedBy: []string{first},
		Actor: trace.Actor{Kind: trace.ActorFront, Model: "haiku"}, Type: "front.block"})
	sink.Emit(trace.Item{ID: trace.NewID(at), TS: at, Trace: "other", Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "x"})
	sink.Close()

	items, err := trace.List(t.Context(), db, trace.Query{Trace: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
	if items[0].Type != "operator.message" || items[1].Type != "front.block" {
		t.Errorf("order: %s, %s", items[0].Type, items[1].Type)
	}
	var data map[string]string
	if err := json.Unmarshal(items[0].Data.(json.RawMessage), &data); err != nil || data["text"] != "hi" {
		t.Errorf("data %v, %v", data, err)
	}
	if items[1].CausedBy[0] != first || items[1].Actor.Model != "haiku" || !items[1].TS.Equal(at) {
		t.Errorf("item 2: %+v", items[1])
	}
	rest, err := trace.List(t.Context(), db, trace.Query{After: items[1].ID})
	if err != nil || len(rest) != 1 || rest[0].Trace != "other" {
		t.Errorf("after: %v, %v", rest, err)
	}
}

// refusing is a sink on a database that takes no item, and that database.
func refusing(t *testing.T, every time.Duration) (*trace.DBSink, *store.DB) {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Write().ExecContext(t.Context(), `CREATE TRIGGER refuse BEFORE INSERT ON items BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	sink := trace.NewDBSink(db, nil)
	trace.SetRetry(sink, every)
	return sink, db
}

// TestFlushLeavesTheRetry: the kept items are tried again also while flushes
// come all the time.
func TestFlushLeavesTheRetry(t *testing.T) {
	t.Parallel()
	sink, db := refusing(t, 100*time.Millisecond)
	defer sink.Close()
	sink.Emit(trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "op", Type: "brain.wake"})
	sink.Flush()
	if _, err := db.Write().ExecContext(t.Context(), `DROP TRIGGER refuse`); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); sink.Unwritten(); {
		if time.Now().After(end) {
			t.Fatal("the item is still unwritten")
		}
		sink.Flush()
	}
}

// TestFailedWriteRestartsTheRetry: a write that failed starts the wait for the
// kept items again, so that they aren't tried between the items of a locked
// database; a Flush doesn't.
func TestFailedWriteRestartsTheRetry(t *testing.T) {
	t.Parallel()
	sink, _ := refusing(t, time.Hour)
	defer sink.Close()
	var waits atomic.Int32
	trace.SetAfter(sink, func(time.Duration) <-chan time.Time {
		waits.Add(1)
		return make(chan time.Time) // never due
	})
	emit := func(typ string) {
		sink.Emit(trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "op", Type: typ})
	}
	// Each Flush returns once the loop has been past what came before it.
	check := func(want int32) {
		t.Helper()
		sink.Flush()
		if got := waits.Load(); got != want {
			t.Fatalf("%d waits started, want %d", got, want)
		}
	}
	emit("brain.wake")
	check(1)
	check(1) // a Flush
	emit("brain.note")
	check(2)
	sink.EmitAll([]trace.Item{{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "op", Type: "brain.note"}})
	check(3)
}

// TestKeptLimit: 256 items wait for another write; of more the oldest are lost.
func TestKeptLimit(t *testing.T) {
	t.Parallel()
	sink, db := refusing(t, time.Hour) // a try in between would change their order
	var ids []string
	for range 300 {
		id := trace.NewID(time.Now())
		ids = append(ids, id)
		sink.Emit(trace.Item{ID: id, TS: time.Now(), Trace: "op", Type: "brain.wake"})
	}
	sink.Flush()
	if _, err := db.Write().ExecContext(t.Context(), `DROP TRIGGER refuse`); err != nil {
		t.Fatal(err)
	}
	sink.Close()
	items, err := trace.List(t.Context(), db, trace.Query{Limit: len(ids)})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.ID)
	}
	if !slices.Equal(got, ids[len(ids)-256:]) {
		t.Errorf("%d items stored, want the newest 256", len(got))
	}
}
