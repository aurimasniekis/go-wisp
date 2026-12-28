package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
)

// TestLookup: a reference reads the secrets folder's file, then the
// environment, never wisp's key-encryption key.
func TestLookup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "PULSE_CREDS"), []byte("from the file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULSE_CREDS", "from the environment")
	t.Setenv("ORBIT_TOKEN", "orbit from the environment")
	t.Setenv("WISP_KEK", "the key")
	lookup := lookupFrom(t.Context(), nil, secrets.Files{Dir: dir})
	for name, want := range map[string]string{"PULSE_CREDS": "from the file\n", "ORBIT_TOKEN": "orbit from the environment", "WISP_KEK": "", "NOPE": ""} {
		if got := lookup(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// TestLookupKEK: the key-encryption key is neither resolved nor listed, by
// its variables' names or, as a file under any name, from the secrets folder.
func TestLookupKEK(t *testing.T) {
	for _, tc := range []struct {
		name string
		// setup places the key and returns what WISP_KEK_FILE names and the
		// names in dir that lead to the key.
		setup func(t *testing.T, dir, outside string) (string, []string)
	}{
		{name: "in the folder", setup: func(t *testing.T, dir, _ string) (string, []string) {
			key := writeKey(t, filepath.Join(dir, "MASTER"))
			symlink(t, key, filepath.Join(dir, "LINK"))
			if err := os.Link(key, filepath.Join(dir, "HARD")); err != nil {
				t.Fatal(err)
			}
			return key, []string{"MASTER", "LINK", "HARD"}
		}},
		{name: "linked from the folder", setup: func(t *testing.T, dir, outside string) (string, []string) {
			key := writeKey(t, filepath.Join(outside, "key"))
			symlink(t, key, filepath.Join(dir, "LINK"))
			return key, []string{"LINK"}
		}},
		{name: "WISP_KEK_FILE is a link", setup: func(t *testing.T, dir, outside string) (string, []string) {
			key := writeKey(t, filepath.Join(dir, "MASTER"))
			symlink(t, key, filepath.Join(outside, "key"))
			return filepath.Join(outside, "key"), []string{"MASTER"}
		}},
		{name: "development key", setup: func(t *testing.T, dir, outside string) (string, []string) {
			symlink(t, writeKey(t, filepath.Join(outside, "dev.kek")), filepath.Join(dir, "LINK"))
			return "", []string{"LINK"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			kekFile, hidden := tc.setup(t, dir, outside)
			writeKey(t, filepath.Join(dir, "ORBIT_TOKEN"))
			for _, name := range []string{"WISP_KEK", "WISP_KEK_FILE"} {
				writeKey(t, filepath.Join(dir, name))
			}
			t.Setenv("WISP_KEK", "the key")
			t.Setenv("WISP_KEK_FILE", kekFile)
			files := secretFiles(dir, filepath.Join(outside, "wisp.db"))
			lookup := lookupFrom(t.Context(), nil, files)
			for _, name := range append(hidden, "WISP_KEK", "WISP_KEK_FILE") {
				if got := lookup(name); got != "" {
					t.Errorf("%s resolved", name)
				}
			}
			if lookup("ORBIT_TOKEN") == "" {
				t.Error("ORBIT_TOKEN not resolved")
			}
			if got := files.Names(); len(got) != 1 || got[0] != "ORBIT_TOKEN" {
				t.Errorf("names %v", got)
			}
		})
	}
}

// TestChatLookupWithoutKEK: without a key-encryption key the user is told,
// and the folder still gives no key.
func TestChatLookupWithoutKEK(t *testing.T) {
	dir := t.TempDir()
	storetest.Seed(t, filepath.Join(dir, "wisp.db"))
	db := filepath.Join(dir, "wisp.db")
	writeKey(t, filepath.Join(dir, "WISP_KEK"))
	t.Setenv(EnvSecretsDir, dir)
	t.Setenv("WISP_KEK", "")
	t.Setenv("WISP_KEK_FILE", "")
	var warn strings.Builder
	lookup, _, err := secretLookup(t.Context(), nil, db, &warn)
	if err != nil {
		t.Fatal(err)
	}
	if lookup("WISP_KEK") != "" {
		t.Error("WISP_KEK resolved")
	}
	if !strings.Contains(warn.String(), "stored secrets are not read") {
		t.Errorf("warning %q", warn.String())
	}
}

// writeKey writes a new key-encryption key to path.
func writeKey(t *testing.T, path string) string {
	t.Helper()
	if err := keyring.WriteKEKFile(path, keyring.GenerateKEK()); err != nil {
		t.Fatal(err)
	}
	return path
}

func symlink(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

// TestUnreadableKEKWarning: a key file that can't be read is warned about
// once, without values, however many secrets are refused for it.
func TestUnreadableKEKWarning(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	value := writeKey(t, filepath.Join(dir, "ORBIT_KEY"))
	b, err := os.ReadFile(value) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(outside, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	old := os.Stderr
	os.Stderr = log
	defer func() { os.Stderr = old }()

	t.Setenv("WISP_KEK", "")
	t.Setenv("WISP_KEK_FILE", filepath.Join(outside, "missing"))
	files := secretFiles(dir, filepath.Join(outside, "wisp.db"))
	lookup := lookupFrom(t.Context(), nil, files)
	for range 3 {
		if lookup("ORBIT_KEY") != "" {
			t.Fatal("a key-shaped value was given")
		}
	}
	got, err := os.ReadFile(log.Name())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(got), "can't be read"); n != 1 {
		t.Errorf("%d warnings: %s", n, got)
	}
	if strings.Contains(string(got), strings.TrimSpace(string(b))) {
		t.Error("the warning holds a value")
	}
}
