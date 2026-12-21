package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
)

// TestLookupKEKByContent: the key-encryption key is recognised by what a file
// holds, so no change to the files while wisp runs gives it away.
func TestLookupKEKByContent(t *testing.T) {
	for _, tc := range []struct {
		name string
		// byValue gives the key in WISP_KEK, not in the file MASTER.
		byValue bool
		// change changes the files after the key is loaded and returns the
		// names in dir that then hold a key.
		change func(t *testing.T, dir string) []string
	}{
		{name: "renamed", change: func(t *testing.T, dir string) []string {
			rename(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "MASTER_OLD"))
			return []string{"MASTER_OLD"}
		}},
		{name: "deleted, a hard link left", change: func(t *testing.T, dir string) []string {
			hardLink(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "HARD"))
			remove(t, filepath.Join(dir, "MASTER"))
			return []string{"HARD"}
		}},
		{name: "rotated, the old file kept", change: func(t *testing.T, dir string) []string {
			rename(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "MASTER_OLD"))
			writeKey(t, filepath.Join(dir, "MASTER"))
			copyFile(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "MASTER_NEW"))
			return []string{"MASTER", "MASTER_OLD", "MASTER_NEW"}
		}},
		{name: "copied", change: func(t *testing.T, dir string) []string {
			copyFile(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "COPY"))
			return []string{"MASTER", "COPY"}
		}},
		{name: "WISP_KEK by value", byValue: true, change: func(t *testing.T, dir string) []string {
			symlink(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "LINK"))
			return []string{"MASTER", "LINK"}
		}},
		{name: "path missing", change: func(t *testing.T, dir string) []string {
			rename(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "MASTER_OLD"))
			// A key this process never saw may be the one now in use.
			writeKey(t, filepath.Join(dir, "UNSEEN"))
			return []string{"MASTER_OLD", "UNSEEN"}
		}},
		{name: "path is a directory", change: func(t *testing.T, dir string) []string {
			rename(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "MASTER_OLD"))
			if err := os.Mkdir(filepath.Join(dir, "MASTER"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeKey(t, filepath.Join(dir, "UNSEEN"))
			return []string{"MASTER_OLD", "UNSEEN"}
		}},
		{name: "file holds no key", change: func(t *testing.T, dir string) []string {
			rename(t, filepath.Join(dir, "MASTER"), filepath.Join(dir, "MASTER_OLD"))
			if err := os.WriteFile(filepath.Join(dir, "MASTER"), []byte("not a key"), 0o600); err != nil {
				t.Fatal(err)
			}
			writeKey(t, filepath.Join(dir, "UNSEEN"))
			// MASTER itself stays refused as the file WISP_KEK_FILE names.
			return []string{"MASTER", "MASTER_OLD", "UNSEEN"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, data := t.TempDir(), t.TempDir()
			master := writeKey(t, filepath.Join(dir, "MASTER"))
			if err := os.WriteFile(filepath.Join(dir, "ORBIT_TOKEN"), []byte("orbit"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(EnvSecretsDir, dir)
			t.Setenv("WISP_KEK_FILE", master)
			t.Setenv("WISP_KEK", "")
			if tc.byValue {
				b, err := os.ReadFile(master)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("WISP_KEK_FILE", "")
				t.Setenv("WISP_KEK", string(b))
			}
			// The same key in the environment under another name.
			b, err := os.ReadFile(master)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("ORBIT_COPY", string(b))
			t.Setenv("ORBIT_REGION", "north")

			db := filepath.Join(data, "wisp.db")
			conn, err := openDB(context.Background(), db)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			lookup, _, err := secretLookup(t.Context(), conn, db, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			_, files, err := openKeyring(t.Context(), conn, db, secretFiles(dir, db))
			if err != nil {
				t.Fatal(err)
			}
			hidden := tc.change(t, dir)

			for _, name := range append(hidden, "ORBIT_COPY", "WISP_KEK", "WISP_KEK_FILE") {
				if lookup(name) != "" {
					t.Errorf("%s resolved", name)
				}
				if _, ok := files.Value(name); ok {
					t.Errorf("%s has a value", name)
				}
			}
			for name, want := range map[string]string{"ORBIT_TOKEN": "orbit", "ORBIT_REGION": "north"} {
				if got := lookup(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			if got := files.Names(); !slices.Equal(got, []string{"ORBIT_TOKEN"}) {
				t.Errorf("names %v", got)
			}
		})
	}
}

// TestFilesOtherKey: a secret that reads as a key, but not wisp's, is given.
func TestFilesOtherKey(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	writeKey(t, filepath.Join(dir, "ORBIT_KEY"))
	t.Setenv("WISP_KEK", "")
	t.Setenv("WISP_KEK_FILE", writeKey(t, filepath.Join(outside, "kek")))
	files := secretFiles(dir, filepath.Join(outside, "wisp.db")).WithKEK(make([]byte, 32))
	if _, ok := files.Value("ORBIT_KEY"); !ok {
		t.Error("ORBIT_KEY not given")
	}
	if got := (secrets.Files{Dir: dir}).Names(); !slices.Equal(got, []string{"ORBIT_KEY"}) {
		t.Errorf("names %v", got)
	}
}

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func hardLink(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Link(to, at); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
