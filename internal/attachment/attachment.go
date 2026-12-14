// Package attachment keeps the files operators send (docs/gateways.md,
// "Files"): a photo or a document from Telegram is stored under
// <data>/attachments/<operator>/<id>, its message names it, and the brain
// reads it with its attachment tool.
package attachment

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// MaxSize is the largest file kept.
const MaxSize = 20 << 20

// ErrNotFound is an unknown attachment.
var ErrNotFound = errors.New("attachment: not found")

// ErrTooLarge is a file over MaxSize.
var ErrTooLarge = fmt.Errorf("attachment: larger than %d MiB", MaxSize>>20)

// Attachment describes a stored file.
type Attachment struct {
	ID       string    `json:"id"`
	Operator string    `json:"operator"`
	Kind     string    `json:"kind"` // photo, document, audio, video, animation
	Name     string    `json:"name"`
	MIME     string    `json:"mime"`
	Size     int64     `json:"size"`
	At       time.Time `json:"at"`
	// Source and Message are where it came from: the source and the
	// gateway's message id.
	Source  string `json:"source,omitempty"`
	Message string `json:"message,omitempty"`
}

// Line is how a message names it: [photo f-…: name, 120 KB].
func (a Attachment) Line() string {
	return fmt.Sprintf("[%s %s: %s, %s]", a.Kind, a.ID, a.Name, HumanSize(a.Size))
}

// HumanSize renders a size for people.
func HumanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}

// Store keeps attachments in a directory.
type Store struct {
	Dir string
	Now func() time.Time
}

// New returns a store in dir.
func New(dir string) *Store { return &Store{Dir: dir, Now: time.Now} }

const metaFile = "meta.json"

// Save copies r (at most MaxSize bytes) into a new attachment.
func (s *Store) Save(a Attachment, r io.Reader) (Attachment, error) {
	if a.Operator == "" || strings.ContainsAny(a.Operator, `/\`) || a.Operator == "." || a.Operator == ".." {
		return Attachment{}, fmt.Errorf("attachment: bad operator %q", a.Operator)
	}
	now := s.Now().UTC()
	a.ID, a.At = "f-"+strings.ToLower(trace.NewID(now)), now
	a.Name = cleanName(a.Name, a.MIME, a.Kind)
	if a.MIME == "" {
		a.MIME = mime.TypeByExtension(filepath.Ext(a.Name))
	}
	if a.MIME == "" {
		a.MIME = "application/octet-stream"
	}
	dir := filepath.Join(s.Dir, a.Operator, a.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Attachment{}, err
	}
	fail := func(err error) (Attachment, error) {
		_ = os.RemoveAll(dir)
		return Attachment{}, err
	}
	f, err := os.OpenFile(filepath.Join(dir, a.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(err)
	}
	n, err := io.Copy(f, io.LimitReader(r, MaxSize+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fail(err)
	}
	if n > MaxSize {
		return fail(ErrTooLarge)
	}
	a.Size = n
	b, _ := json.Marshal(a)
	if err := os.WriteFile(filepath.Join(dir, metaFile), b, 0o600); err != nil {
		return fail(err)
	}
	return a, nil
}

// cleanName keeps a file name's last element, or makes one up.
func cleanName(name, mimeType, kind string) string {
	name = filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), `\`, "/"))
	if name == "." || name == "/" || name == ".." || name == metaFile {
		name = ""
	}
	if name == "" {
		ext, ok := preferredExt[mimeType]
		if !ok {
			ext = ".bin"
			if exts, _ := mime.ExtensionsByType(mimeType); len(exts) > 0 {
				ext = exts[0]
			}
		}
		if kind == "photo" && mimeType == "" {
			ext = ".jpg"
		}
		name = kind + ext
	}
	return name
}

// preferredExt are the usual extensions, where the system's MIME table
// lists a rare one first (image/jpeg: .jfif).
var preferredExt = map[string]string{
	"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"video/mp4": ".mp4", "audio/mpeg": ".mp3", "audio/ogg": ".ogg", "application/pdf": ".pdf", "text/plain": ".txt",
}

// Get returns an attachment of the operator.
func (s *Store) Get(operator, id string) (Attachment, error) {
	if !validID(id) || strings.ContainsAny(operator, `/\`) || operator == "" || operator == "." || operator == ".." {
		return Attachment{}, ErrNotFound
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, operator, id, metaFile)) //nolint:gosec // checked id and operator
	if err != nil {
		return Attachment{}, ErrNotFound
	}
	var a Attachment
	if err := json.Unmarshal(b, &a); err != nil || a.ID != id {
		return Attachment{}, ErrNotFound
	}
	return a, nil
}

// Open opens an attachment's file.
func (s *Store) Open(operator, id string) (Attachment, *os.File, error) {
	a, err := s.Get(operator, id)
	if err != nil {
		return Attachment{}, nil, err
	}
	f, err := os.Open(filepath.Join(s.Dir, operator, id, a.Name)) //nolint:gosec // from our own metadata
	if err != nil {
		return Attachment{}, nil, ErrNotFound
	}
	return a, f, nil
}

// Path returns an attachment and its file's path.
func (s *Store) Path(operator, id string) (Attachment, string, error) {
	a, err := s.Get(operator, id)
	if err != nil {
		return Attachment{}, "", err
	}
	return a, filepath.Join(s.Dir, operator, id, a.Name), nil
}

func validID(id string) bool {
	if !strings.HasPrefix(id, "f-") || len(id) < 4 {
		return false
	}
	for _, r := range id[2:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}

// Prune removes attachments stored before cutoff and returns how many.
func (s *Store) Prune(cutoff time.Time) (int, error) {
	ops, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, op := range ops {
		if !op.IsDir() {
			continue
		}
		ents, err := os.ReadDir(filepath.Join(s.Dir, op.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range ents {
			a, err := s.Get(op.Name(), e.Name())
			if err != nil || !a.At.Before(cutoff) {
				continue
			}
			if err := os.RemoveAll(filepath.Join(s.Dir, op.Name(), e.Name())); err != nil {
				errs = append(errs, err)
				continue
			}
			n++
		}
	}
	return n, errors.Join(errs...)
}
