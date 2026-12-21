package secrets

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
// folder: a name Hidden refuses, and, under any name, the file WISP_KEK_FILE
// or DevKEK leads to (the file itself, so links to it too; not a copy).
type Files struct {
	Dir string
	// DevKEK is the development key-encryption key's path, if there is one.
	DevKEK string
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
	if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() || f.isKEK(st) {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(fh, MaxFileValue+1))
	if err != nil || len(b) > MaxFileValue {
		return "", false
	}
	return string(b), true
}

// isKEK reports whether st is a file holding the key-encryption key.
func (f Files) isKEK(st os.FileInfo) bool {
	for _, p := range []string{os.Getenv(EnvKEKFile), f.DevKEK} {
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
