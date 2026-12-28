package live_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestWaiting: a gateway's message waits until the gateway is done with it or
// the Front has it.
func TestWaiting(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	put := func(ago time.Duration, typ string, data map[string]any) {
		t.Helper()
		at := now.Add(-ago)
		if err := trace.Insert(ctx, db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: typ, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	inbox := func(ago time.Duration, id string) {
		put(ago, "gateway.inbox", map[string]any{"message": id, "kind": "file", "user": int64(1001)})
	}
	inbox(8*24*time.Hour, "tg-ancient")
	inbox(25*time.Hour, "tg-expired")
	inbox(time.Hour, "tg-stale")
	inbox(5*time.Minute, "tg-done")
	put(4*time.Minute, "gateway.inbox", map[string]any{"message": "tg-done", "done": true})
	inbox(3*time.Minute, "tg-taken")
	put(2*time.Minute, "operator.message", map[string]any{"id": "tg-taken"})
	for range 3 {
		inbox(2*time.Minute, "tg-tried")
	}
	inbox(time.Minute, "tg-fresh")
	put(time.Minute, "telegram.file", map[string]any{"message": "tg-fresh", "attachment": "f-1"})

	// One message id on two accounts of wisp's: what ends one leaves the other.
	of := func(ago time.Duration, account int64, done bool) {
		d := map[string]any{"message": "tg-both", "account": account}
		if done {
			d["done"] = true
		} else {
			d["kind"], d["user"] = "file", int64(1001)
		}
		put(ago, "gateway.inbox", d)
	}
	of(50*time.Second, 9001, false)
	of(40*time.Second, 9002, false)
	put(40*time.Second, "telegram.file", map[string]any{"message": "tg-both", "account": int64(9002), "attachment": "f-2"})
	of(30*time.Second, 9002, true)
	// Only items as new as the week are read at all: by their ids, which the
	// index orders.
	old := now.Add(-8 * 24 * time.Hour)
	if err := trace.Insert(ctx, db, trace.Item{ID: trace.NewID(old), TS: now, Trace: "me", Type: "gateway.inbox",
		Data: map[string]any{"message": "tg-old-id"}}); err != nil {
		t.Fatal(err)
	}

	// Finished while the clock was set back: the end is older than the start.
	inbox(5*time.Minute, "tg-setback")
	put(6*time.Minute, "gateway.inbox", map[string]any{"message": "tg-setback", "done": true})
	// What ended this one is still to be written.
	inbox(5*time.Minute, "tg-late")
	flush := func() { put(time.Second, "gateway.inbox", map[string]any{"message": "tg-late", "done": true}) }

	got, err := live.New(live.Config{DB: db, Flush: flush}).Waiting(ctx, "me")
	if err != nil {
		t.Fatal(err)
	}
	w := func(id string, stale, expired bool, file string) front.Waiting {
		return front.Waiting{Message: id, Kind: "file", User: 1001, Stale: stale, Expired: expired, Attachment: file}
	}
	want := []front.Waiting{w("tg-expired", true, true, ""), w("tg-stale", true, false, ""), w("tg-tried", true, false, ""),
		w("tg-fresh", false, false, "f-1"), {Message: "tg-both", Kind: "file", User: 1001, Account: 9001}}
	if len(got) != len(want) {
		t.Fatalf("waiting %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("waiting[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
