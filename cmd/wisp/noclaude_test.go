package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fakeEntry struct {
	name, body string
	kind       byte // tar.TypeReg when zero
}

func fakeTar(t *testing.T, entries ...fakeEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.kind, Mode: 0o755}
		switch e.kind {
		case 0:
			h.Typeflag, h.Size = tar.TypeReg, int64(len(e.body))
		case tar.TypeSymlink:
			h.Linkname = e.body
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func layerName(i int) string { return "blobs/sha256/" + strings.Repeat("a", i+1) }

// fakeSave is what docker save writes: JSON documents and layers as blobs.
func fakeSave(t *testing.T, layers ...[]byte) []byte {
	t.Helper()
	names := []string{}
	var blobs []fakeEntry
	for i, l := range layers {
		names = append(names, layerName(i))
		blobs = append(blobs, fakeEntry{name: layerName(i), body: string(l)})
	}
	return fakeTar(t, append([]fakeEntry{{name: "index.json", body: `{"schemaVersion":2}`}, manifest(t, names...)}, blobs...)...)
}

// manifest is docker save's manifest.json, naming the image's layers.
func manifest(t *testing.T, layers ...string) fakeEntry {
	t.Helper()
	b, err := json.Marshal([]map[string]any{{"Layers": layers}})
	if err != nil {
		t.Fatal(err)
	}
	return fakeEntry{name: "manifest.json", body: string(b)}
}

// No published image may hold Claude Code: scripts/check-no-claude.py reads every layer of docker save.
func TestCheckNoClaude(t *testing.T) {
	const binary = "a fake Claude Code"
	sum := sha256.Sum256([]byte(binary))
	pin := hex.EncodeToString(sum[:])
	root := t.TempDir()
	for name, text := range map[string]string{
		"Dockerfile": "ARG CLAUDE_CODE_SHA256=" + strings.Repeat("0", 64) + "\n" +
			"ADD --checksum=sha256:${CLAUDE_CODE_SHA256} \\\n  https://downloads.claude.ai/x/claude /claude\n",
		"docker/brain.Dockerfile": "ADD --checksum=sha256:" + pin + " \\\n  https://downloads.claude.ai/x/claude /claude\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	clean := fakeTar(t,
		fakeEntry{name: "usr/bin/wisp", body: "wisp"},
		fakeEntry{name: "usr/share/doc/go-x/claude/", kind: tar.TypeDir},
		fakeEntry{name: "usr/share/doc/go-x/claude/LICENSE", body: "text"},
		fakeEntry{name: "home/x/.local/share/claude/versions/", kind: tar.TypeDir})
	file := func(name string) []byte { return fakeTar(t, fakeEntry{name: name, body: "other"}) }
	// A layer whose second header is damaged: what follows it, Claude Code here, is never listed.
	two := fakeTar(t, fakeEntry{name: "a", body: "x"}, fakeEntry{name: "usr/bin/claude", body: "x"})
	damaged := bytes.Clone(two)
	damaged[1024] ^= 0xff
	// A second download without a checksum of its own, as when a pin moves where it is not recognised.
	moved := t.TempDir()
	if err := os.CopyFS(moved, os.DirFS(root)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moved, "docker/brain.Dockerfile"), []byte("ADD --checksum=sha256:"+pin+" \\\n  https://downloads.claude.ai/x/claude /claude\n"+
		"ADD --checksum=sha256:${OTHER} \\\n  https://downloads.claude.ai/y/claude /claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cut := fakeSave(t, clean, clean)

	for _, c := range []struct {
		name  string
		save  []byte
		root  string
		found string // empty: the image passes
	}{
		{"clean", fakeSave(t, clean, gzipped(t, clean)), root, ""},
		{"binary", fakeSave(t, clean, file("usr/local/bin/claude")), root, "usr/local/bin/claude"},
		{"windows binary", fakeSave(t, file("opt/claude.exe")), root, "claude.exe"},
		{"link", fakeSave(t, fakeTar(t, fakeEntry{name: "usr/bin/claude", body: "x", kind: tar.TypeSymlink})), root, "usr/bin/claude"},
		{"npm package", fakeSave(t, gzipped(t, file("usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"))), root, "claude-code/cli.js"},
		{"installer's version", fakeSave(t, file("root/.local/share/claude/versions/2.1.0")), root, "claude/versions/2.1.0"},
		{"deleted by a later layer", fakeSave(t, file("bin/claude"), file("bin/.wh.claude")), root, "bin/claude"},
		{"renamed", fakeSave(t, fakeTar(t, fakeEntry{name: "usr/bin/helper", body: binary})), root, "usr/bin/helper (the checksum"},
		{"unreadable layer", fakeSave(t, clean, []byte(strings.Repeat("not a tar ", 100))), root, "as a layer"},
		{"no layer", fakeSave(t), root, "no layer"},
		{"not an archive", []byte("nothing"), root, "cannot read"},
		{"no pins", fakeSave(t, clean), t.TempDir(), "Dockerfile"},
		{"a moved pin", fakeSave(t, clean), moved, "1 Claude Code checksums for 2 downloads"},
		{"damaged layer", fakeSave(t, damaged), root, "damaged or cut"},
		{"layer cut after a member", fakeSave(t, two[:1024]), root, "damaged or cut"},
		{"layer cut inside its end", fakeSave(t, clean[:len(clean)-512]), root, "damaged or cut"},
		{"compressed layer cut", fakeSave(t, gzipped(t, clean)[:40]), root, "as a layer"},
		{"stream cut between the layers", cut[:len(cut)-1024-512-len(clean)], root, "cannot read"},
		{"stream cut at its end", cut[:len(cut)-1024], root, "cut short"},
		{"a layer of the manifest is missing", fakeTar(t, manifest(t, layerName(0), layerName(1)), fakeEntry{name: layerName(0), body: string(clean)}), root, "were not read"},
		{"no manifest", fakeTar(t, fakeEntry{name: layerName(0), body: string(clean)}), root, "no manifest.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command("python3", "-I", "../../scripts/check-no-claude.py", "--root", c.root, "image")
			cmd.Stdin = bytes.NewReader(c.save)
			out, err := cmd.CombinedOutput()
			switch {
			case c.found == "" && err != nil:
				t.Errorf("failed: %v\n%s", err, out)
			case c.found != "" && err == nil:
				t.Errorf("passed: %s", out)
			case c.found != "" && !strings.Contains(string(out), c.found):
				t.Errorf("does not say %q: %s", c.found, out)
			}
		})
	}
}
