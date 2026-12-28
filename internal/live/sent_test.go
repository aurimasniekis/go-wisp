package live_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestSentNote: a sent message's note is found for its operator and wisp's
// account only.
func TestSentNote(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	for _, it := range []struct {
		operator, message, note string
		account                 int64
	}{
		{"me", "tg-501", "note-mine", 9001},
		{"them", "tg-501", "note-theirs", 9001},
		{"me", "tg-501", "note-other-account", 9002},
		{"them", "tg-502", "note-only-theirs", 9001},
	} {
		if err := trace.Insert(ctx, db, trace.Item{ID: trace.NewID(now), TS: now, Trace: it.operator, Type: "telegram.note",
			Data: map[string]any{"message": it.message, "account": it.account, "note": it.note}}); err != nil {
			t.Fatal(err)
		}
	}
	m := live.New(live.Config{DB: db})
	cases := []struct {
		name, operator, message string
		account                 int64
		want                    string
	}{
		{"its own", "me", "tg-501", 9001, "note-mine"},
		{"another operator's", "them", "tg-501", 9001, "note-theirs"},
		{"another account's", "me", "tg-501", 9002, "note-other-account"},
		{"only another operator's", "me", "tg-502", 9001, ""},
		{"only another account's", "them", "tg-502", 9002, ""},
		{"not recorded", "me", "tg-900", 9001, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := m.SentNote(ctx, tc.operator, tc.account, tc.message)
			if err != nil || got != tc.want {
				t.Errorf("SentNote = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
