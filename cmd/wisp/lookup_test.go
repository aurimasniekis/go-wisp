package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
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
