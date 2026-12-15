package setup_test

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Not parallel: it adds to front.PastPrompts for a while.
func TestUpgradeBuiltins(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{operator()}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	ps := prompts.New(db, nil)
	if up, err := setup.UpgradeBuiltins(ctx, ps, "setup"); err != nil || len(up) != 0 {
		t.Fatalf("current built-ins: %v, %v", up, err)
	}

	// The stored Front prompt is an older built-in: it gets the current one.
	old := "You are {{.Persona.Name}}, an older built-in.\n"
	past := front.PastPrompts
	front.PastPrompts = append([]string{sum(old)}, past...)
	defer func() { front.PastPrompts = past }()
	if _, err := ps.PublishBody(ctx, "setup", prompts.Front, old, ""); err != nil {
		t.Fatal(err)
	}
	if up, err := setup.UpgradeBuiltins(ctx, ps, "setup"); err != nil || !slices.Equal(up, []string{prompts.Front}) {
		t.Fatalf("older built-in: %v, %v", up, err)
	}
	if p, _ := ps.Get(ctx, prompts.Front); p.Latest.Body != front.DefaultPrompt || p.Latest.Number != 3 {
		t.Fatalf("latest: v%d", p.Latest.Number)
	}

	// An edited prompt, or one with a draft open, is left alone.
	if _, err := ps.PublishBody(ctx, "dev", prompts.Front, "You are {{.Persona.Name}}, edited.\n", ""); err != nil {
		t.Fatal(err)
	}
	if up, _ := setup.UpgradeBuiltins(ctx, ps, "setup"); len(up) != 0 {
		t.Errorf("edited: updated %v", up)
	}
	if _, err := ps.PublishBody(ctx, "setup", prompts.Front, old, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.SaveDraft(ctx, "dev", prompts.Front, "You are {{.Persona.Name}}, a draft.\n", "", 0); err != nil {
		t.Fatal(err)
	}
	if up, _ := setup.UpgradeBuiltins(ctx, ps, "setup"); len(up) != 0 {
		t.Errorf("with a draft: updated %v", up)
	}
}
