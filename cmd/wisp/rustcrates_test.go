package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The brain's image ships the licence texts of the crates linked into ripgrep: docker/sources/rust-crates.sh fails
// the build when one is missing.
func TestRustCrateLicences(t *testing.T) {
	for _, tool := range []string{"jq", "curl", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	const deps = `{"packages":[{"name":"rg","version":"1.0.0","source":"local","root":true},
		{"name":"memchr","version":"2.0.0","source":"crates.io"},
		{"name":"cc","version":"1.0.0","source":"crates.io","kind":"build"}]}`
	for _, c := range []struct {
		name  string
		files []fakeEntry // of the crate
		deps  string
		lock  string // empty: the crate's own checksum
		fail  string // empty: the script succeeds
	}{
		{name: "with its texts", files: []fakeEntry{{name: "memchr-2.0.0/LICENSE-MIT", body: "MIT"}}, deps: deps},
		{name: "without one", files: []fakeEntry{{name: "memchr-2.0.0/README.md", body: "x"}}, deps: deps, fail: "memchr 2.0.0 has no licence text"},
		{name: "an empty one", files: []fakeEntry{{name: "memchr-2.0.0/LICENSE"}}, deps: deps, fail: "has no licence text"},
		{name: "another file", files: []fakeEntry{{name: "memchr-2.0.0/LICENSE", body: "MIT"}}, deps: deps, lock: strings.Repeat("0", 64), fail: "does not match the checksum"},
		{name: "from git", files: nil, deps: strings.ReplaceAll(deps, `"crates.io"`, `"git"`), fail: "comes from git"},
		{name: "no list", files: nil, deps: `{"packages":[]}`, fail: "no crate"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			crate := gzipped(t, fakeTar(t, c.files...))
			sum := sha256.Sum256(crate)
			if c.lock == "" {
				c.lock = hex.EncodeToString(sum[:])
			}
			for name, data := range map[string][]byte{
				"deps.json":                        []byte(c.deps),
				"Cargo.lock":                       fmt.Appendf(nil, "[[package]]\nname = \"memchr\"\nversion = \"2.0.0\"\nchecksum = \"%s\"\n", c.lock),
				"crates/memchr/memchr-2.0.0.crate": crate,
			} {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(dir, "licences")
			cmd := exec.Command("sh", "../../docker/sources/rust-crates.sh", filepath.Join(dir, "deps.json"), filepath.Join(dir, "Cargo.lock"), out)
			cmd.Env = append(os.Environ(), "CRATES_URL=file://"+filepath.Join(dir, "crates"))
			said, err := cmd.CombinedOutput()
			switch {
			case c.fail == "" && err != nil:
				t.Fatalf("failed: %v\n%s", err, said)
			case c.fail != "" && (err == nil || !strings.Contains(string(said), c.fail)):
				t.Fatalf("want a failure saying %q: %v\n%s", c.fail, err, said)
			case c.fail == "":
				if got, err := os.ReadFile(filepath.Join(out, "memchr-2.0.0", "LICENSE-MIT")); err != nil || string(got) != "MIT" {
					t.Errorf("the text: %q %v", got, err)
				}
			}
		})
	}
}
