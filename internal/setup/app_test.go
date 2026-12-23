package setup_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// olderSetup is a database whose setup was stored before the app's sources
// existed; own is a source it has besides.
func olderSetup(t *testing.T, own ...front.Source) (*store.DB, setup.Stores) {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	d := setup.Default()
	d.Operators = []persona.Operator{operator()}
	d.Catalog.Sources = append(slices.DeleteFunc(d.Catalog.Sources, func(s front.Source) bool { return s.Channel == front.ChannelApp }), own...)
	st := setup.NewStores(db)
	if _, err := setup.Seed(t.Context(), st, d, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `DELETE FROM meta WHERE key = 'setup.ios_sources'`); err != nil {
		t.Fatal(err)
	}
	return db, st
}

func appSources(t *testing.T, db *store.DB) (out []front.Source) {
	t.Helper()
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range d.Catalog.Sources {
		if s.ID == front.SourceApp || s.ID == front.SourceAppVoice {
			out = append(out, s)
		}
	}
	return out
}

// TestAddAppSources: an existing setup gets the app's sources once; deleted
// ones don't come back.
func TestAddAppSources(t *testing.T) {
	t.Parallel()
	db, st := olderSetup(t)
	if has, err := setup.HasApp(t.Context(), db.Read()); has || err != nil {
		t.Fatalf("before: %v, %v", has, err)
	}
	if added, err := setup.AddAppSources(t.Context(), st); !added || err != nil {
		t.Fatalf("the first start: %v, %v", added, err)
	}
	got := appSources(t, db)
	if len(got) != 2 || got[0].Channel != front.ChannelApp || got[1].Companion != front.SourceApp {
		t.Fatalf("sources %+v", got)
	}
	if has, err := setup.HasApp(t.Context(), db.Read()); !has || err != nil {
		t.Errorf("after: %v, %v", has, err)
	}
	for _, id := range []string{front.SourceAppVoice, front.SourceApp} {
		if _, err := st.Config.Apply(t.Context(), "test", config.Write{Kind: setup.KindSource, ID: id, Delete: true}); err != nil {
			t.Fatal(err)
		}
	}
	if added, err := setup.AddAppSources(t.Context(), st); added || err != nil || len(appSources(t, db)) != 0 {
		t.Errorf("after they were deleted: %v, %v, %+v", added, err, appSources(t, db))
	}
}

// A source that already has one of the ids is left alone.
func TestAddAppSourcesKeepsOwn(t *testing.T) {
	t.Parallel()
	own := front.Source{ID: front.SourceApp, Channel: "web", Summary: "mine", In: front.Text, Out: front.Text, Companion: front.SourceApp}
	db, st := olderSetup(t, own)
	if _, err := setup.AddAppSources(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	got := appSources(t, db)
	i := slices.IndexFunc(got, func(s front.Source) bool { return s.ID == front.SourceApp })
	if len(got) != 2 || got[i].Summary != "mine" {
		t.Errorf("sources %+v", got)
	}
	if has, err := setup.HasApp(t.Context(), db.Read()); has || err != nil {
		t.Errorf("a source of another channel counts: %v, %v", has, err)
	}
}

// A setup imported with its own sources keeps just those.
func TestImportedSourcesStay(t *testing.T) {
	t.Parallel()
	db, st := olderSetup(t)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.Save(t.Context(), st, d, "own.yaml"); err != nil {
		t.Fatal(err)
	}
	if added, err := setup.AddAppSources(t.Context(), st); added || err != nil || len(appSources(t, db)) != 0 {
		t.Errorf("%v, %v, %+v", added, err, appSources(t, db))
	}
}
