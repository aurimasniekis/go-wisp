// Package store owns SQLite access: connection setup, schema migrations and
// transactions. The database runs in WAL mode with a single writer connection
// (immediate transactions) and a small read-only pool. It follows the store of
// the sibling applications (docs/dev/conventions.md).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

// DB holds separate writer and reader handles for one SQLite file.
type DB struct {
	W    *sql.DB
	R    *sql.DB
	path string
}

// Options configures Open.
type Options struct {
	Path       string
	Migrations fs.FS
	// Readers is the size of the read-only pool; 4 when zero.
	Readers int
	Log     *slog.Logger
}

// Open opens the database, creating it if needed, and applies pending
// migrations.
func Open(ctx context.Context, o Options) (*DB, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Readers <= 0 {
		o.Readers = 4
	}
	if err := os.MkdirAll(filepath.Dir(o.Path), 0o700); err != nil {
		return nil, fmt.Errorf("store: create data dir: %w", err)
	}
	if err := privateFiles(o.Path); err != nil {
		return nil, err
	}
	base := url.Values{}
	for _, p := range []string{"journal_mode(WAL)", "busy_timeout(10000)", "foreign_keys(1)", "synchronous(NORMAL)"} {
		base.Add("_pragma", p)
	}
	wq := cloneValues(base)
	wq.Set("_txlock", "immediate")
	w, err := sql.Open("sqlite", "file:"+o.Path+"?"+wq.Encode())
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	w.SetMaxOpenConns(1)
	w.SetConnMaxIdleTime(0)
	rq := cloneValues(base)
	rq.Add("_pragma", "query_only(1)")
	r, err := sql.Open("sqlite", "file:"+o.Path+"?"+rq.Encode())
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	r.SetMaxOpenConns(o.Readers)
	db := &DB{W: w, R: r, path: o.Path}
	if err := w.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: open database: %w", err)
	}
	if o.Migrations != nil {
		if err := db.migrate(ctx, o.Migrations, o.Log); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}

// Close closes both handles.
func (db *DB) Close() error { return errors.Join(db.R.Close(), db.W.Close()) }

// Path returns the database file path.
func (db *DB) Path() string { return db.path }

// Tx runs fn in an immediate write transaction. The single writer connection
// serializes all write transactions.
func (db *DB) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// privateFiles makes the database and its WAL and shared-memory files
// owner-only. SQLite creates the -wal and -shm files with the database file's
// mode, so a 0600 database keeps them private too.
func privateFiles(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		err = f.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("store: create database: %w", err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: protect %s: %w", filepath.Base(p), err)
		}
	}
	return nil
}

var migrationName = regexp.MustCompile(`^(\d{17})_([a-z0-9]+(?:_[a-z0-9]+)*)_up\.sql$`)

type migration struct {
	version int64
	name    string
	sql     string
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		v, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return nil, err
		}
		b, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: m[2], sql: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func (db *DB) migrate(ctx context.Context, fsys fs.FS, log *slog.Logger) error {
	if _, err := db.W.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("store: init migrations table: %w", err)
	}
	all, err := loadMigrations(fsys)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	applied, maxApplied, err := appliedVersions(ctx, db.W)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	known := map[int64]bool{}
	for _, m := range all {
		known[m.version] = true
	}
	for v := range applied {
		if !known[v] {
			return fmt.Errorf("store: database has migration %d unknown to this binary; refusing to run an older version against a newer schema", v)
		}
	}
	for _, m := range all {
		if applied[m.version] {
			continue
		}
		if m.version < maxApplied {
			return fmt.Errorf("store: migration %d is older than the newest applied migration %d; refusing out-of-order apply", m.version, maxApplied)
		}
		err := db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, m.sql); err != nil {
				return fmt.Errorf("store: apply migration %d_%s: %w", m.version, m.name, err)
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`,
				m.version, m.name, time.Now().UnixMilli())
			return err
		})
		if err != nil {
			return err
		}
		log.Info("db.migration.applied", "db", filepath.Base(db.path), "version", m.version, "name", m.name)
	}
	return nil
}

func appliedVersions(ctx context.Context, q *sql.DB) (map[int64]bool, int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	applied := map[int64]bool{}
	var maxApplied int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, 0, err
		}
		applied[v] = true
		maxApplied = max(maxApplied, v)
	}
	return applied, maxApplied, rows.Err()
}

// SchemaVersion returns the newest applied migration version.
func (db *DB) SchemaVersion(ctx context.Context) (int64, error) {
	var v sql.NullInt64
	err := db.R.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	return v.Int64, err
}
