package attachment

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// StagePrefix begins the name of the hidden folder a file is written into
// before it is kept. A crash can leave one behind; it is never an attachment.
const StagePrefix = ".upload-"

// Staged is a file that was written to disk and is not an attachment yet: the
// caller looks at it, then keeps or discards it.
type Staged struct {
	s   *Store
	a   Attachment
	dir string
}

// Stage copies r (at most MaxSize bytes) into a hidden folder and flushes it to
// disk. a.Kind must be set; a.MIME is the declared type, and Sniff decides the
// stored one.
func (s *Store) Stage(a Attachment, r io.Reader) (_ *Staged, err error) {
	if !validOperator(a.Operator) {
		return nil, fmt.Errorf("attachment: bad operator %q", a.Operator)
	}
	br := bufio.NewReaderSize(r, 512)
	head, peekErr := br.Peek(512)
	if peekErr != nil && !errors.Is(peekErr, io.EOF) {
		return nil, peekErr
	}
	now := s.Now().UTC()
	a.ID, a.At = "f-"+strings.ToLower(trace.NewID(now)), now
	a.MIME = Sniff(head, a.Name, a.MIME)
	a.Name = cleanName(a.Name, a.MIME, a.Kind)
	p := &Staged{s: s, dir: filepath.Join(s.Dir, a.Operator, StagePrefix+a.ID)}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			p.Discard()
		}
	}()
	a.Size, err = writeSynced(filepath.Join(p.dir, a.Name), io.LimitReader(br, MaxSize+1))
	if err != nil {
		return nil, err
	}
	if a.Size > MaxSize {
		return nil, ErrTooLarge
	}
	b, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	if _, err := writeSynced(filepath.Join(p.dir, metaFile), strings.NewReader(string(b))); err != nil {
		return nil, err
	}
	if err := syncDir(p.dir); err != nil {
		return nil, err
	}
	p.a = a
	return p, nil
}

// Attachment describes the staged file.
func (p *Staged) Attachment() Attachment { return p.a }

// Path is where the staged file's bytes are.
func (p *Staged) Path() string { return filepath.Join(p.dir, p.a.Name) }

// Keep makes the file an attachment. It is on disk, with its folders, when
// Keep returns.
func (p *Staged) Keep() error {
	op := filepath.Join(p.s.Dir, p.a.Operator)
	if err := os.Rename(p.dir, filepath.Join(op, p.a.ID)); err != nil {
		return err
	}
	for _, dir := range []string{op, p.s.Dir, filepath.Dir(p.s.Dir)} {
		if err := syncDir(dir); err != nil {
			return errors.Join(err, p.s.Remove(p.a.Operator, p.a.ID))
		}
	}
	return nil
}

// Discard removes a staged file that wasn't kept.
func (p *Staged) Discard() { _ = os.RemoveAll(p.dir) }

// Remove deletes an attachment's folder. One that isn't there is no error.
func (s *Store) Remove(operator, id string) error {
	if !validID(id) || !validOperator(operator) {
		return ErrNotFound
	}
	return os.RemoveAll(filepath.Join(s.Dir, operator, id))
}

// ErrDamaged is a file whose description was read and doesn't describe it.
var ErrDamaged = errors.New("attachment: damaged description")

// Lookup opens an attachment's file, and tells a file that is not there from
// one that can't be read: the error wraps fs.ErrNotExist only for the former.
func (s *Store) Lookup(operator, id string) (*os.File, error) {
	if !validID(id) || !validOperator(operator) {
		return nil, fs.ErrNotExist
	}
	dir := filepath.Join(s.Dir, operator, id)
	b, err := os.ReadFile(filepath.Join(dir, metaFile)) //nolint:gosec // checked id and operator
	if err != nil {
		return nil, err
	}
	var a Attachment
	if err := json.Unmarshal(b, &a); err != nil || a.ID != id || a.Name != filepath.Base(a.Name) {
		return nil, fmt.Errorf("attachment: %s: %w", id, ErrDamaged)
	}
	return os.Open(filepath.Join(dir, a.Name)) //nolint:gosec // from our own description
}

func writeSynced(path string, r io.Reader) (n int64, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // inside the store
	if err != nil {
		return 0, err
	}
	n, err = io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	return n, errors.Join(err, f.Close())
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the store's own folders
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
