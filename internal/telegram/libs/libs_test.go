package libs

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// archive builds a zip of name → content.
func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, content := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(content))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// server serves path → body and counts requests.
func server(t *testing.T, files map[string][]byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestInstallAndFind(t *testing.T) {
	td := archive(t, map[string]string{"tdlib/lib/libtdjson.so": "TD", "tdlib/lib/libtdjson_private.a": "static", "tdlib/include/x.h": "h"})
	ntg := archive(t, map[string]string{"lib/libntgcalls.so": "NTG", "include/ntgcalls.h": "h"})
	srv, n := server(t, map[string][]byte{"/td.zip": td, "/ntg.zip": ntg})
	list := []Pin{
		{Name: TDJSON, Version: "1", URL: srv.URL + "/td.zip", SHA256: sum(td), Member: "tdlib/lib/libtdjson.so", File: "libtdjson.so"},
		{Name: NTgCalls, Version: "2", URL: srv.URL + "/ntg.zip", SHA256: sum(ntg), Member: "lib/libntgcalls.so", File: "libntgcalls.so"},
	}
	dir := t.TempDir()
	p, err := install(t.Context(), dir, srv.Client(), list, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if p.TDJSON != filepath.Join(dir, "libtdjson.so") || p.NTgCalls != filepath.Join(dir, "libntgcalls.so") {
		t.Fatalf("paths = %+v", p)
	}
	if b, _ := os.ReadFile(p.TDJSON); string(b) != "TD" {
		t.Errorf("libtdjson = %q", b)
	}
	// Only the libraries and the manifest: no static archives, headers or leftovers.
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "libntgcalls.so,libtdjson.so,manifest.json" {
		t.Errorf("dir = %v", names)
	}
	// Installed at the pinned versions: nothing is downloaded again.
	if _, err := install(t.Context(), dir, srv.Client(), list, "linux"); err != nil || n.Load() != 2 {
		t.Errorf("second install: %v, %d requests", err, n.Load())
	}
	if got, err := find(dir, list, "linux"); err != nil || got != p {
		t.Errorf("find = %+v, %v", got, err)
	}
	// A new pin makes the installed library outdated.
	list[1].SHA256 = strings.Repeat("0", 64)
	if _, err := find(dir, list, "linux"); err == nil || !strings.Contains(err.Error(), "install again") {
		t.Errorf("outdated: %v", err)
	}
}

func TestChecksumMismatch(t *testing.T) {
	td := archive(t, map[string]string{"tdlib/lib/libtdjson.so": "TD"})
	srv, _ := server(t, map[string][]byte{"/td.zip": td})
	dir := t.TempDir()
	list := []Pin{{Name: TDJSON, URL: srv.URL + "/td.zip", SHA256: sum([]byte("something else")), Member: "tdlib/lib/libtdjson.so", File: "libtdjson.so"}}
	_, err := install(t.Context(), dir, srv.Client(), list, "linux")
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("err = %v", err)
	}
	if exists(filepath.Join(dir, "libtdjson.so")) {
		t.Error("a library from an archive that failed its check was installed")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("leftovers: %v", entries)
	}
}

func TestArchivePathsAreIgnored(t *testing.T) {
	// An archive naming files outside the directory, and the member under a
	// traversing name too: only the exact member is read, into a fixed name.
	td := archive(t, map[string]string{"../../evil.so": "x", "/abs/evil.so": "x", "tdlib/lib/../lib/libtdjson.so": "x", "tdlib/lib/libtdjson.so": "TD"})
	srv, _ := server(t, map[string][]byte{"/td.zip": td})
	root := t.TempDir()
	dir := filepath.Join(root, "a", "lib")
	list := []Pin{{Name: TDJSON, URL: srv.URL + "/td.zip", SHA256: sum(td), Member: "tdlib/lib/libtdjson.so", File: "libtdjson.so"}}
	if _, err := install(t.Context(), dir, srv.Client(), list, "linux"); err != nil {
		t.Fatal(err)
	}
	var found []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, _ error) error {
		if info != nil && !info.IsDir() {
			found = append(found, strings.TrimPrefix(path, root))
		}
		return nil
	})
	if strings.Join(found, ",") != "/a/lib/libtdjson.so,/a/lib/manifest.json" {
		t.Errorf("files = %v", found)
	}
	if _, err := os.Stat("/abs/evil.so"); err == nil {
		t.Error("an absolute path from the archive was written")
	}
}

func TestMissingMember(t *testing.T) {
	td := archive(t, map[string]string{"tdlib/lib/other.so": "x"})
	srv, _ := server(t, map[string][]byte{"/td.zip": td})
	list := []Pin{{Name: TDJSON, URL: srv.URL + "/td.zip", SHA256: sum(td), Member: "tdlib/lib/libtdjson.so", File: "libtdjson.so"}}
	if _, err := install(t.Context(), t.TempDir(), srv.Client(), list, "linux"); err == nil || !strings.Contains(err.Error(), "not in the archive") {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadFails(t *testing.T) {
	srv, _ := server(t, nil)
	list := []Pin{{Name: TDJSON, URL: srv.URL + "/missing.zip", SHA256: sum(nil), Member: "x", File: "libtdjson.so"}}
	if _, err := install(t.Context(), t.TempDir(), srv.Client(), list, "linux"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v", err)
	}
}

func TestFindOwnBuilds(t *testing.T) {
	dir := t.TempDir()
	if _, err := find(dir, nil, "darwin"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("empty dir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(dir, "libtdjson.dylib"), []byte("x"), 0o755)
	p, err := find(dir, nil, "darwin")
	if err != nil || p.TDJSON != filepath.Join(dir, "libtdjson.dylib") || p.NTgCalls != "" {
		t.Fatalf("find = %+v, %v", p, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "libntgcalls.dylib"), []byte("x"), 0o755)
	if p, _ := find(dir, nil, "darwin"); p.NTgCalls != filepath.Join(dir, "libntgcalls.dylib") {
		t.Errorf("ntgcalls = %q", p.NTgCalls)
	}
}

func TestPins(t *testing.T) {
	for _, plat := range [][2]string{{"darwin", "arm64"}, {"darwin", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}} {
		list, err := Pins(plat[0], plat[1])
		if err != nil || len(list) == 0 || list[0].Name != TDJSON {
			t.Errorf("%v: %v %v", plat, list, err)
		}
		for _, p := range list {
			if len(p.SHA256) != 64 || !strings.HasPrefix(p.URL, "https://github.com/") {
				t.Errorf("%v: bad pin %+v", plat, p)
			}
		}
	}
	if _, err := Pins("windows", "amd64"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("windows: %v", err)
	}
}
