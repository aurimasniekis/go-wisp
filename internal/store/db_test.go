package store_test

import (
	"context"
	"database/sql"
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

// TestOpenAtOnce: when another process applies a migration first, or holds
// the database, opening goes on instead of failing.
func TestOpenAtOnce(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]string{
		"reads first":  `SELECT COUNT(*) FROM sqlite_schema`,
		"writes first": `CREATE TABLE IF NOT EXISTS other (x INTEGER) STRICT`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "wisp.db")
			runs := 0
			table := func(before func()) []sqlmigrate.Migration {
				return []sqlmigrate.Migration{{Version: 1, Name: "one", Func: func(ctx context.Context, tx *sql.Tx) error {
					var n int
					if first[0] == 'S' {
						if err := tx.QueryRowContext(ctx, first).Scan(&n); err != nil {
							return err
						}
						before()
					} else {
						before()
						if _, err := tx.ExecContext(ctx, first); err != nil {
							return err
						}
					}
					_, err := tx.ExecContext(ctx, `CREATE TABLE one (x INTEGER) STRICT`)
					return err
				}}}
			}
			open := func(ms []sqlmigrate.Migration) {
				db, err := store.Open(t.Context(), store.Options{Path: path, Extra: ms})
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if v, err := db.SchemaVersion(t.Context()); err != nil || v != 1 {
					t.Errorf("version %d, %v", v, err)
				}
			}
			open(table(func() {
				if runs++; runs == 1 {
					open(table(func() {})) // the other process, in between
				}
			}))
			if runs != 1 {
				t.Errorf("the migration ran %d times, want 1 and then found applied", runs)
			}
		})
	}
}

// TestOpenFailedMigration: a migration that fails by itself isn't tried again.
func TestOpenFailedMigration(t *testing.T) {
	t.Parallel()
	runs := 0
	boom := errors.New("disk full")
	_, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Extra: []sqlmigrate.Migration{
		{Version: 1, Name: "one", Func: func(context.Context, *sql.Tx) error { runs++; return boom }}}})
	if !errors.Is(err, boom) || runs != 1 {
		t.Errorf("err = %v after %d runs", err, runs)
	}
}
