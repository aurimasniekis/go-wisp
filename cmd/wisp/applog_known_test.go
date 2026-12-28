package main

import (
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestKnownOperator(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	d.Brain.Image = "brain:test"
	if _, err := setup.Seed(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"me": true, "gone": false} {
		if got, err := knownOperator(db)(t.Context(), id); err != nil || got != want {
			t.Errorf("%s: %v, %v", id, got, err)
		}
	}
}
