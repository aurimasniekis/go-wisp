package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/sqlmigrate"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestOpenMigrates(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "data", "wisp.db")
	for range 2 { // the second open finds nothing to apply
		db, err := store.Open(t.Context(), store.Options{Path: path, Migrations: migrations.Main(), Extra: migrations.Go()})
		if err != nil {
			t.Fatal(err)
		}
		v, err := db.SchemaVersion(t.Context())
		if err != nil || v == 0 {
			t.Fatalf("schema version %d, %v", v, err)
		}
		var n int
		if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM items`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("database mode %v, want 0600", info.Mode().Perm())
	}
}

func TestOpenRefusesUnknownMigration(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "wisp.db")
	newer := fstest.MapFS{
		"20261214000000000_one.up.sql": {Data: []byte(`CREATE TABLE one (x INTEGER) STRICT;`)},
		"20261215000000000_two.up.sql": {Data: []byte(`CREATE TABLE two (x INTEGER) STRICT;`)},
	}
	db, err := store.Open(t.Context(), store.Options{Path: path, Migrations: newer})
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	older := fstest.MapFS{"20261214000000000_one.up.sql": newer["20261214000000000_one.up.sql"]}
	if _, err := store.Open(t.Context(), store.Options{Path: path, Migrations: older}); !errors.Is(err, sqlmigrate.ErrTooNew) {
		t.Errorf("err = %v, want ErrTooNew", err)
	}
}

func TestTxRollsBack(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_ = db.Tx(t.Context(), "test", func(tx *store.Tx) error {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO meta(key, value, updated_at) VALUES ('k', '{}', 1)`); err != nil {
			t.Fatal(err)
		}
		return os.ErrClosed
	})
	var n int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM meta`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows after rollback: %d, %v", n, err)
	}
}
