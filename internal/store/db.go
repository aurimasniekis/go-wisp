// Package store opens Wisp's SQLite database and applies its schema
// migrations, with go-x sqlitedb (WAL, one writer, a reader pool, retrying
// immediate transactions) and go-x sqlmigrate (forward-only, checksummed
// migrations).
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"time"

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
	Path string
	// Migrations are SQL migration files; Extra are migrations in Go.
	Migrations fs.FS
	Extra      []sqlmigrate.Migration
	Log        *slog.Logger
	// Durable makes every commit of this handle wait until it is on disk
	// (synchronous=FULL), and with it every earlier commit of any handle on
	// the file. Without it a power cut can lose the last commits.
	Durable bool
}

// Open opens the database, creating it (mode 0600) if needed, and applies
// pending migrations.
func Open(ctx context.Context, o Options) (*DB, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	var opts []sqlitedb.Option
	if o.Durable {
		opts = append(opts, sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
	}
	sdb, err := sqlitedb.Open(ctx, o.Path, opts...)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	db := &DB{sdb}
	if o.Migrations != nil || len(o.Extra) > 0 {
		if err := db.migrate(ctx, o.Migrations, o.Extra, o.Log); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

func (db *DB) migrate(ctx context.Context, fsys fs.FS, extra []sqlmigrate.Migration, log *slog.Logger) error {
	var ms []sqlmigrate.Migration
	if fsys != nil {
		var err error
		if ms, err = sqlmigrate.Load(fsys); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	ms = append(ms, extra...)
	m, err := sqlmigrate.New(ms, sqlmigrate.WithLogger(log))
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := db.convertVersions(ctx, log); err != nil {
		return fmt.Errorf("store: convert schema_migrations: %w", err)
	}
	if err := db.up(ctx, m); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return nil
}

// upWait is how long up tries again while another process has the database.
const upWait = 30 * time.Second

// up applies the pending migrations. Several commands started at once on an
// old database all try to: a migration that fails because the database is
// busy, or because another process applied it first, is no failure. Each one
// is a transaction, so nothing of a failed attempt is left.
func (db *DB) up(ctx context.Context, m *sqlmigrate.Migrator) error {
	for start := time.Now(); ; {
		_, err := m.Up(ctx, db.Write())
		if err == nil {
			return nil
		}
		again := sqlitedb.IsBusy(err) && time.Since(start) < upWait
		var me *sqlmigrate.MigrationError
		if !again && errors.As(err, &me) {
			st, serr := m.Status(ctx, db.Write())
			again = serr == nil && slices.ContainsFunc(st.Applied, func(r sqlmigrate.Record) bool { return r.Version == me.Version })
		}
		if !again {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// schemaMigrations is the table of applied migrations as of sqlmigrate 0.3.0.
const schemaMigrations = `CREATE TABLE schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    applied_at INTEGER NOT NULL
) STRICT`

// convertVersions moves the table of applied migrations from the form of
// sqlmigrate 0.2.0 (BIGINT columns, microseconds), which 0.3.0 refuses, to the
// one of 0.3.0. It is no migration itself, as the table must be right before
// any can run. The checksums are copied, not computed again, so that a
// migration edited after it ran is still found.
func (db *DB) convertVersions(ctx context.Context, log *slog.Logger) error {
	converted := false
	err := db.Tx(ctx, "store.convert_versions", func(tx *Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('schema_migrations') WHERE name = 'version' AND type = 'BIGINT'`).Scan(&n); err != nil {
			return err
		}
		if converted = n > 0; !converted {
			return nil
		}
		for _, q := range []string{
			`ALTER TABLE schema_migrations RENAME TO schema_migrations_old`,
			schemaMigrations,
			`INSERT INTO schema_migrations (version, name, checksum, applied_at)
				SELECT version, name, checksum, applied_at / 1000 FROM schema_migrations_old`,
			`DROP TABLE schema_migrations_old`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && converted {
		log.InfoContext(ctx, "store: converted the table of applied migrations")
	}
	return err
}

// SchemaVersion returns the newest applied migration version.
func (db *DB) SchemaVersion(ctx context.Context) (int64, error) {
	var v int64
	err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v)
	return v, err
}

// FromMicros returns the time of an INTEGER column that holds microseconds,
// as the tables of wisp's own do; go-x's hold milliseconds.
func FromMicros(us int64) time.Time { return time.UnixMicro(us).UTC() }
