// Package store opens Wisp's SQLite database and applies its schema
// migrations, with go-x sqlitedb (WAL, one writer, a reader pool, retrying
// immediate transactions) and go-x sqlmigrate (forward-only, checksummed
// migrations).
package store

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlmigrate"
	_ "modernc.org/sqlite" // pure-Go SQLite driver, registered as "sqlite"
)

// DB is the database. Read() and Write() are the reader pool and the
// single writer; Tx runs a write transaction.
type DB struct {
	*sqlitedb.DB
}

// Tx is a write or read transaction.
type Tx = sqlitedb.Tx

// Options configures Open.
type Options struct {
	Path       string
	Migrations fs.FS
	Log        *slog.Logger
}

// Open opens the database, creating it (mode 0600) if needed, and applies
// pending migrations.
func Open(ctx context.Context, o Options) (*DB, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	sdb, err := sqlitedb.Open(ctx, o.Path)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	db := &DB{sdb}
	if o.Migrations != nil {
		if err := db.migrate(ctx, o.Migrations, o.Log); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

func (db *DB) migrate(ctx context.Context, fsys fs.FS, log *slog.Logger) error {
	ms, err := sqlmigrate.Load(fsys)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	m, err := sqlmigrate.New(ms, sqlmigrate.WithLogger(log))
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if _, err := m.Up(ctx, db.Write()); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return nil
}

// SchemaVersion returns the newest applied migration version.
func (db *DB) SchemaVersion(ctx context.Context) (int64, error) {
	var v int64
	err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v)
	return v, err
}
