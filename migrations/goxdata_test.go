package migrations_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/sqlkeystore"
	"github.com/aurimasniekis/go-x/sqlmigrate"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestModuleSchemas: the migrations make the tables and indexes the go-x
// modules in go.mod would make themselves. When it fails after a module's
// update, that version needs a migration of its own.
func TestModuleSchemas(t *testing.T) {
	ctx := t.Context()
	open := func(o store.Options) *store.DB {
		o.Path = filepath.Join(t.TempDir(), "wisp.db")
		db, err := store.Open(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	schema := func(db *store.DB) map[string]string {
		rows, err := db.Read().QueryContext(ctx, `SELECT name, sql FROM sqlite_schema WHERE sql IS NOT NULL`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var name, sql string
			if err := rows.Scan(&name, &sql); err != nil {
				t.Fatal(err)
			}
			out[name] = sql
		}
		return out
	}
	modules := open(store.Options{})
	mem, err := memory.NewSQL(modules.Write())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range append(mem.Schema(), sqlstore.Schema, auditchain.Schema, changefeed.Schema, sqlkeystore.Schema, sqlmigrate.Schema) {
		if _, err := modules.Write().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	got := schema(open(store.Options{Migrations: migrations.Main(), Extra: migrations.Go()}))
	for name, want := range schema(modules) {
		if got[name] != want && !strings.HasPrefix(name, "sqlite_") {
			t.Errorf("%s:\n got %s\nwant %s", name, got[name], want)
		}
	}
	for _, old := range []string{"sessions", "api_tokens", "oidc_states", "auth_backoff"} {
		if got[old] != "" {
			t.Errorf("the old table %s is still there", old)
		}
	}
}

// TestGoXDataUnusedFeed: a feed that never had a change starts at 1.
func TestGoXDataUnusedFeed(t *testing.T) {
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var seq int64
	if err := db.Write().QueryRowContext(t.Context(), `INSERT INTO changes (at, type, id, action) VALUES (1, 'a', 'b', 'c') RETURNING seq`).Scan(&seq); err != nil || seq != 1 {
		t.Errorf("first change: %d %v", seq, err)
	}
}
