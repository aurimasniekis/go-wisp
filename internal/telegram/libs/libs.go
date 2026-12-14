// Package libs installs and finds the native libraries the Telegram gateway
// loads at run time (docs/gateways.md, "Native libraries"): TDLib's JSON
// interface (tdjson) and NTgCalls. Builds are pinned per platform and their
// archives checked against SHA-256s compiled in; only the shared library is
// taken out of each archive, under a fixed name, so an archive's own paths
// never decide where anything is written.
package libs

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
)

// Library names, as Paths and the manifest know them.
const (
	TDJSON   = "tdjson"
	NTgCalls = "ntgcalls"
)

// Versions of the pinned builds.
const (
	TDLibVersion    = "1.8.61"
	NTgCallsVersion = "3.0.7"
)

// Limits on what is downloaded and unpacked.
const (
	maxArchive = 256 << 20 // the largest pinned archive is about 54 MB
	maxLibrary = 512 << 20 // the largest library is about 130 MB
)

// Pin is one pinned build: an archive, its SHA-256 and the library in it.
type Pin struct {
	Name    string // TDJSON or NTgCalls
	Version string
	URL     string
	SHA256  string
	// Member is the library's path in the archive; File the name it is
	// installed under.
	Member string
	File   string
}

const (
	tdlibRelease    = "https://github.com/FedericoBruzzone/tdlib-rs/releases/download/v1.4.0/"
	ntgcallsRelease = "https://github.com/pytgcalls/ntgcalls/releases/download/v" + NTgCallsVersion + "/"
)

func tdlib(platform, sha, ext string) Pin {
	return Pin{
		Name: TDJSON, Version: TDLibVersion, SHA256: sha,
		URL:    tdlibRelease + "tdlib-" + TDLibVersion + "-" + platform + ".zip",
		Member: "tdlib/lib/libtdjson." + ext, File: "libtdjson." + ext,
	}
}

func ntgcalls(platform, sha, ext string) Pin {
	return Pin{
		Name: NTgCalls, Version: NTgCallsVersion, SHA256: sha,
		URL:    ntgcallsRelease + "ntgcalls." + platform + "-shared_libs.zip",
		Member: "lib/libntgcalls." + ext, File: "libntgcalls." + ext,
	}
}

// pins by GOOS/GOARCH. NTgCalls publishes no macOS x86_64 build: there
// Telegram works without calls.
var pins = map[string][]Pin{
	"darwin/arm64": {
		tdlib("macos-aarch64", "6600d1fbc6ebf7a3df669b9ae84d48265a28f3c7456a2b64cfd0327aceb88620", "dylib"),
		ntgcalls("macos-arm64", "3977496e1e497924991fec215d32fdf3c35545959f4bb622fefb6bd6467d9b70", "dylib"),
	},
	"darwin/amd64": {
		tdlib("macos-x86_64", "2e96b32a8b92d86629b1f116f1e40fd2eed9e7373584cfd947304b90a07013a6", "dylib"),
	},
	"linux/amd64": {
		tdlib("linux-x86_64", "997069633f54306ada33776d2c4a530017d2e7325a22e0f12701d52438c37383", "so"),
		ntgcalls("linux-x86_64", "817bf6e070d96117ed3d9e96f61be1f922e699104ed9ab47a59e3b22dc1d2d6a", "so"),
	},
	"linux/arm64": {
		tdlib("linux-aarch64", "1c9ef54dd34ca5a4053e22853aad763eda80b4188e5a2b22beaa1fa715efbc0a", "so"),
		ntgcalls("linux-arm64", "7ef80b08045c0c2f1d114b745b8bb50306ef34f27bf7682894c4d5aad7625c81", "so"),
	},
}

// ErrUnsupported means there are no pinned builds for the platform.
var ErrUnsupported = errors.New("libs: no pinned Telegram libraries for this platform")

// ErrNotInstalled means a directory holds no usable TDLib.
var ErrNotInstalled = errors.New("libs: the Telegram libraries are not installed")

// Pins returns the pinned builds for a platform (GOOS, GOARCH).
func Pins(goos, goarch string) ([]Pin, error) {
	p, ok := pins[goos+"/"+goarch]
	if !ok {
		return nil, fmt.Errorf("%w (%s/%s)", ErrUnsupported, goos, goarch)
	}
	return append([]Pin(nil), p...), nil
}

// Paths are the libraries to load. NTgCalls is empty where there is no
// build of it (calls are then off).
type Paths struct {
	TDJSON   string
	NTgCalls string
}

// DefaultDir is where Install puts the libraries for a data directory.
func DefaultDir(dataDir string) string { return filepath.Join(dataDir, "lib") }

const manifestFile = "manifest.json"

// manifest records what Install put in a directory.
type manifest map[string]struct {
	Version string `json:"version"`
	SHA256  string `json:"archive_sha256"`
	File    string `json:"file"`
}

// Install downloads the platform's pinned libraries into dir, checking each
// archive's SHA-256, and returns their paths. Libraries already installed
// at the pinned version are kept. A nil client means http.DefaultClient.
func Install(ctx context.Context, dir string, client *http.Client) (Paths, error) {
	list, err := Pins(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return Paths{}, err
	}
	return install(ctx, dir, client, list, runtime.GOOS)
}

func install(ctx context.Context, dir string, client *http.Client, list []Pin, goos string) (Paths, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return Paths{}, err
	}
	m := readManifest(dir)
	for _, p := range list {
		if have, ok := m[p.Name]; ok && have.SHA256 == p.SHA256 && exists(filepath.Join(dir, p.File)) {
			continue
		}
		if err := fetch(ctx, client, dir, p); err != nil {
			return Paths{}, fmt.Errorf("libs: %s %s: %w", p.Name, p.Version, err)
		}
		m[p.Name] = struct {
			Version string `json:"version"`
			SHA256  string `json:"archive_sha256"`
			File    string `json:"file"`
		}{p.Version, p.SHA256, p.File}
		if err := writeManifest(dir, m); err != nil {
			return Paths{}, err
		}
	}
	return find(dir, list, goos)
}

// Find returns the libraries in dir: the ones Install put there at the
// pinned versions, or, in a directory without a manifest (your own builds),
// libtdjson and libntgcalls by name. It reports ErrNotInstalled when there
// is no TDLib, and an error naming the library when Install's were made for
// other versions.
func Find(dir string) (Paths, error) {
	list, err := Pins(runtime.GOOS, runtime.GOARCH)
	if err != nil && !errors.Is(err, ErrUnsupported) {
		return Paths{}, err
	}
	return find(dir, list, runtime.GOOS)
}

// find looks in dir; list is the platform's pins (nil when it has none,
// which leaves only a directory of your own builds).
func find(dir string, list []Pin, goos string) (Paths, error) {
	ext := "so"
	if goos == "darwin" {
		ext = "dylib"
	}
	var p Paths
	if _, err := os.Stat(filepath.Join(dir, manifestFile)); err == nil && list != nil {
		m := readManifest(dir)
		for _, pin := range list {
			have, ok := m[pin.Name]
			path := filepath.Join(dir, pin.File)
			switch {
			case !ok || !exists(path):
				return Paths{}, fmt.Errorf("%w: %s is missing in %s", ErrNotInstalled, pin.Name, dir)
			case have.SHA256 != pin.SHA256:
				return Paths{}, fmt.Errorf("libs: %s in %s is %s, not the pinned %s: install again", pin.Name, dir, have.Version, pin.Version)
			}
			if pin.Name == TDJSON {
				p.TDJSON = path
			} else {
				p.NTgCalls = path
			}
		}
		return p, nil
	}
	if path := filepath.Join(dir, "libtdjson."+ext); exists(path) {
		p.TDJSON = path
	} else {
		return Paths{}, fmt.Errorf("%w in %s", ErrNotInstalled, dir)
	}
	if path := filepath.Join(dir, "libntgcalls."+ext); exists(path) {
		p.NTgCalls = path
	}
	return p, nil
}

// fetch downloads p's archive into dir, checks it, and installs its library.
func fetch(ctx context.Context, client *http.Client, dir string, p Pin) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", p.URL, res.Status)
	}
	archive, err := os.CreateTemp(dir, ".download-*.zip")
	if err != nil {
		return err
	}
	defer func() { _ = archive.Close(); _ = os.Remove(archive.Name()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(archive, h), io.LimitReader(res.Body, maxArchive+1))
	if err != nil {
		return err
	}
	if n > maxArchive {
		return fmt.Errorf("download %s: larger than %d bytes", p.URL, maxArchive)
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != p.SHA256 {
		return fmt.Errorf("download %s: SHA-256 %s, want %s", p.URL, sum, p.SHA256)
	}
	return extract(archive, n, p.Member, filepath.Join(dir, p.File))
}

// extract writes the archive's member to dst (through a temporary file in
// dst's directory, renamed into place). Only member is read; its name in the
// archive never becomes a path.
func extract(r io.ReaderAt, size int64, member, dst string) error {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	for _, f := range z.File {
		if f.Name != member || f.FileInfo().IsDir() {
			continue
		}
		if f.UncompressedSize64 > maxLibrary {
			return fmt.Errorf("%s: larger than %d bytes", member, maxLibrary)
		}
		in, err := f.Open()
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		out, err := os.CreateTemp(filepath.Dir(dst), ".lib-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(out.Name()) }()
		n, err := io.Copy(out, io.LimitReader(in, maxLibrary+1))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if n > maxLibrary {
			return fmt.Errorf("%s: larger than %d bytes", member, maxLibrary)
		}
		return os.Rename(out.Name(), dst)
	}
	return fmt.Errorf("%s is not in the archive", member)
}

func readManifest(dir string) manifest {
	m := manifest{}
	b, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func writeManifest(dir string, m manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".manifest.json")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, manifestFile))
}

func exists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}
