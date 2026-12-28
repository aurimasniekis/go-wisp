package main

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
)

// TestCompleteSetup: a start of wisp serve gives a setup from before the iOS
// app its sources, once.
func TestCompleteSetup(t *testing.T) {
	t.Parallel()
	db, err := openDB(t.Context(), storetest.Path(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := setup.NewStores(db)
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	d.Catalog.Sources = slices.DeleteFunc(d.Catalog.Sources, func(s front.Source) bool { return s.Channel == front.ChannelApp })
	if _, err := setup.Seed(t.Context(), st, d, "test"); err != nil {
		t.Fatal(err)
	}
	// As a wisp that didn't know them left it.
	if _, err := db.Write().ExecContext(t.Context(), "DELETE FROM meta WHERE key = 'setup.ios_sources'"); err != nil {
		t.Fatal(err)
	}
	start := func(want bool) {
		t.Helper()
		if err := completeSetup(t.Context(), st, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
		if has, err := setup.HasApp(t.Context(), db.Read()); has != want || err != nil {
			t.Fatalf("the app's source is there: %v (%v), want %v", has, err, want)
		}
	}
	start(true)
	if err := setup.Save(t.Context(), st, d, "test"); err != nil { // they are deleted
		t.Fatal(err)
	}
	start(false)
}
