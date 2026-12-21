package secrets_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
)

func TestFiles(t *testing.T) {
	dir := t.TempDir()
	creds := "-----BEGIN NATS USER JWT-----\neyJ0\n------END NATS USER JWT------\n"
	write := func(name, v string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("PULSE_CREDS", creds)
	write("README.md", "not a secret name")
	write("TOO_BIG", strings.Repeat("x", secrets.MaxFileValue+1))
	if err := os.Mkdir(filepath.Join(dir, "A_DIR"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := secrets.Files{Dir: dir}
	if v, ok := f.Value("PULSE_CREDS"); !ok || v != creds {
		t.Errorf("PULSE_CREDS = %q %v", v, ok)
	}
	for _, name := range []string{"README.md", "TOO_BIG", "A_DIR", "../PULSE_CREDS", "MISSING"} {
		if _, ok := f.Value(name); ok {
			t.Errorf("%s should have no value", name)
		}
	}
	if got := f.Names(); len(got) != 1 || got[0] != "PULSE_CREDS" {
		t.Errorf("names %v", got)
	}
	if _, ok := (secrets.Files{}).Value("PULSE_CREDS"); ok {
		t.Error("no folder, no files")
	}
	if !secrets.Hidden("WISP_KEK") || !secrets.Hidden("WISP_KEK_FILE") || secrets.Hidden("PULSE_CREDS") {
		t.Error("hidden")
	}
	write("WISP_KEK", "the key")
	write("MASTER", "the key")
	t.Setenv(secrets.EnvKEKFile, filepath.Join(dir, "MASTER"))
	if got := f.Names(); len(got) != 1 || got[0] != "PULSE_CREDS" {
		t.Errorf("names with the key in the folder %v", got)
	}
}
