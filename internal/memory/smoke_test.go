package memory_test

import (
	"os"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestSmokeDream runs one real dream (claude -p on this host, at most $0.50)
// over the operator "me" of a database: WISP_MEMORY_SMOKE=path/to/copy.db.
// It writes that database, so give it a copy (sqlite3 wisp.db ".backup copy.db").
func TestSmokeDream(t *testing.T) {
	path := os.Getenv("WISP_MEMORY_SMOKE")
	if path == "" {
		t.Skip("WISP_MEMORY_SMOKE not set")
	}
	db, err := store.Open(t.Context(), store.Options{Path: path, Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc, err := memory.New(memory.Config{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	p, err := svc.Dream(t.Context(), "me", memory.Settings{Enabled: true, MaxCostUSD: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("took %v status %s cost %s summary %q", time.Since(t0), p.Status, p.Spend.Cost, p.Report.Summary)
	for _, op := range p.Accepted {
		t.Logf("OP %s %s: %s\n%s", op.Kind, op.Path, op.Reason, op.Content)
		for _, r := range op.Evidence {
			t.Logf("   cites %s %q", r.ID, r.Quote)
		}
	}
	for _, r := range p.Rejected {
		t.Logf("REFUSED %s %s: %s\n%s", r.Op.Kind, r.Op.Path, r.Reason, r.Op.Content)
	}
	for _, f := range p.Report.Findings {
		t.Logf("FINDING %s: %s", f.Kind, f.Text)
	}
	text, rev, err := svc.For("me").Prompt(t.Context())
	t.Logf("PROMPT rev=%s err=%v\n%s", rev, err, text)
}
