// Package storetest gives tests a database that is already migrated. Running
// every migration takes most of a second under the race detector, so it is done
// once for each test binary and the file is copied. The migrations themselves
// are tested in packages store and migrations.
package storetest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

var template = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "storetest")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "wisp.db")
	db, err := store.Open(context.Background(), store.Options{Path: path, Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	// The copy is of this one file, so all of the database has to be in it.
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("storetest: the closed database left a write-ahead log")
	}
	return os.ReadFile(path) //nolint:gosec // the file made above
})

// Seed writes a migrated, otherwise new database to path, unless there is a
// file already.
func Seed(tb testing.TB, path string) {
	tb.Helper()
	if _, err := os.Stat(path); err == nil {
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		tb.Fatal(err)
	}
	data, err := template()
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		tb.Fatal(err)
	}
}

// Path is the path of a new migrated database in a directory of the test's own.
func Path(tb testing.TB) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "wisp.db")
	Seed(tb, path)
	return path
}
