package secrets

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/keyring"
)

// MaxFileValue is the largest secret file read, as large as a stored value.
const MaxFileValue = 64 << 10

// Files are secrets the deployment keeps as files, one per name, in a
// folder it mounts (Docker's and Kubernetes' /run/secrets, say): the file
// PULSE_CREDS holds ${PULSE_CREDS}'s value, read as it is, line breaks and
// all. Files are read when a value is looked up, so a changed file counts
// from its next use. An empty Dir has none.
//
// Wisp's key-encryption key is never one of them, though it may sit in the
// folder. Refused are a name Hidden refuses; under any name, the file
// WISP_KEK_FILE or DevKEK leads to (so links to it too); and any file whose
// content is the key (IsKEK), so copies and renamed files too.
type Files struct {
	Dir string
	// DevKEK is the development key-encryption key's path, if there is one.
	DevKEK string
	// Unreadable, when set, is told why a key file can't be read each time a
	// value is refused for that. The error never holds a file's content.
	Unreadable func(error)
	// loaded is the digest of the key this process loaded (WithKEK).
	loaded *[sha256.Size]byte
}

// WithKEK returns f knowing the key-encryption key this process loaded, so
// that it stays refused whatever becomes of where it was read from. Only the
// key's digest is kept.
func (f Files) WithKEK(kek []byte) Files {
	sum := sha256.Sum256(kek)
	f.loaded = &sum
	return f
}

// Value reads a secret's file.
func (f Files) Value(name string) (string, bool) {
	if f.Dir == "" || !ValidName(name) || Hidden(name) {
		return "", false
	}
	fh, err := os.Open(filepath.Join(f.Dir, name)) //nolint:gosec // a checked name in the secrets folder
	if err != nil {
		return "", false
	}
	defer fh.Close()
	if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() || f.isKEKFile(st) {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(fh, MaxFileValue+1))
	if err != nil || len(b) > MaxFileValue || f.IsKEK(string(b)) {
		return "", false
	}
	return string(b), true
}

// IsKEK reports whether value is, or may be, the key-encryption key: it reads
// as a key (keyring.ParseKEK) that is the one this process loaded, the one
// WISP_KEK holds, or the one now in the file WISP_KEK_FILE or DevKEK names.
//
// When such a file is named but its key can't be read, any value that reads
// as a key may be it (the file may hold a newer key than the loaded one), so
// all of those are refused. Other values can't be the key and are not
// affected. A DevKEK that does not exist names no key.
func (f Files) IsKEK(value string) bool {
	sum, ok := kekDigest(value)
	if !ok {
		return false
	}
	is := func(other [sha256.Size]byte) bool { return subtle.ConstantTimeCompare(sum[:], other[:]) == 1 }
	if f.loaded != nil && is(*f.loaded) {
		return true
	}
	if env, ok := kekDigest(kekEnv(EnvKEK)); ok && is(env) {
		return true
	}
	if p := kekEnv(EnvKEKFile); p != "" {
		cur, err := kekFileDigest(p)
		if err != nil {
			f.unreadable(err)
		}
		if err != nil || is(cur) {
			return true
		}
	}
	if f.DevKEK != "" {
		cur, err := kekFileDigest(f.DevKEK)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			f.unreadable(err)
			return true
		}
		if err == nil && is(cur) {
			return true
		}
	}
	return false
}

func (f Files) unreadable(err error) {
	if f.Unreadable != nil {
		f.Unreadable(err)
	}
}

// kekDigest is the digest of the key s reads as, if it reads as one.
func kekDigest(s string) ([sha256.Size]byte, bool) {
	kek, err := keyring.ParseKEK(s)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	defer clear(kek)
	return sha256.Sum256(kek), true
}

// maxKEKFile is more than any key file holds (keyring.LoadKEK's limit).
const maxKEKFile = 1 << 10

var errNoKEK = errors.New("secrets: no key in the key file")

// kekFileDigest is the digest of the key in the file at path. Unlike
// keyring.LoadKEK it does not mind the file's mode or owner: a key in a file
// left open to others is still the key. Errors never hold the content.
func kekFileDigest(path string) (sum [sha256.Size]byte, err error) {
	// Stat first: opening a FIFO would block.
	st, err := os.Stat(path) //nolint:gosec // the operator's own key path
	if err != nil {
		return sum, err
	}
	if !st.Mode().IsRegular() {
		return sum, errNoKEK
	}
	fh, err := os.Open(path) //nolint:gosec // the operator's own key path
	if err != nil {
		return sum, err
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, maxKEKFile+1))
	defer clear(b)
	if err != nil {
		return sum, err
	}
	sum, ok := kekDigest(string(b))
	if !ok || len(b) > maxKEKFile {
		return sum, errNoKEK
	}
	return sum, nil
}

// isKEKFile reports whether st is the file WISP_KEK_FILE or DevKEK leads to.
func (f Files) isKEKFile(st os.FileInfo) bool {
	for _, p := range []string{kekEnv(EnvKEKFile), f.DevKEK} {
		if p == "" {
			continue
		}
		if kek, err := os.Stat(p); err == nil && os.SameFile(st, kek) { //nolint:gosec // the operator's own key path
			return true
		}
	}
	return false
}

// Names are the secrets the folder has: its files named like secrets.
func (f Files) Names() []string {
	if f.Dir == "" {
		return nil
	}
	ents, err := os.ReadDir(f.Dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if ValidName(e.Name()) {
			if _, ok := f.Value(e.Name()); ok {
				out = append(out, e.Name())
			}
		}
	}
	slices.Sort(out)
	return out
}

// Hidden are names never given to a ${NAME} reference, from the secrets
// folder or the environment: those of wisp's own key-encryption key, which the stored secrets exist to keep
// out of the setup's reach.
func Hidden(name string) bool {
	return strings.HasPrefix(name, EnvKEK) // and EnvKEKFile
}
