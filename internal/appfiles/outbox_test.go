package appfiles

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

func (r *rig) kept(t *testing.T, name, source string, b []byte) attachment.Attachment {
	t.Helper()
	a, err := r.store.Upload(attachment.Attachment{Operator: "alice", Name: name, Source: source}, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestShown(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, file, source string
		bytes              []byte
		kind               string
		width, height      int
	}{
		{"a photo", "a.png", "worker", pngImage(t, 40, 30), KindPhoto, 40, 30},
		{"the longest side", "a.png", "worker", pngImage(t, photoSide, 2), KindPhoto, photoSide, 2},
		{"too wide", "a.png", "worker", pngImage(t, photoSide+1, 2), KindDocument, photoSide + 1, 2},
		{"too large", "a.png", "worker", append(pngImage(t, 4, 4), make([]byte, photoBytes)...), KindDocument, 4, 4},
		{"turned", "a.jpg", "worker", turnedJPEG(t, 40, 30, binary.BigEndian, 6), KindPhoto, 30, 40},
		{"a webp", "a.webp", "worker", []byte("RIFF\x10\x00\x00\x00WEBPVP8 \x00\x00\x00\x00"), KindDocument, 0, 0},
		{"a picture that can't be measured", "a.png", "worker", []byte("\x89PNG\r\n\x1a\nnot one"), KindDocument, 0, 0},
		{"a text", "a.txt", "worker", []byte("hello"), KindDocument, 0, 0},
		{"the operator's large photo", "a.png", "telegram_chat", pngImage(t, photoSide+1, 2), KindPhoto, photoSide + 1, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			a := r.kept(t, tt.file, tt.source, tt.bytes)
			f, err := r.Shown(t.Context(), "alice", a)
			if err != nil {
				t.Fatal(err)
			}
			if f.ID != a.ID || f.Kind != tt.kind || f.Width != tt.width || f.Height != tt.height || f.Size != int64(len(tt.bytes)) ||
				f.Name != tt.file || f.Gone() {
				t.Errorf("%+v", f)
			}
		})
	}
}

// A file that was deleted gets a record that says so; while the whole store is
// missing nothing is marked.
func TestShownDeleted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	// The name holds a bidirectional control, which the record loses.
	a := r.kept(t, "a"+string(rune(0x202e))+".png", "worker", pngImage(t, 4, 4))
	if err := r.store.Remove("alice", a.ID); err != nil {
		t.Fatal(err)
	}
	f, err := r.Shown(t.Context(), "alice", a)
	if err != nil || !f.Gone() || f.Kind != KindDocument || f.Name != "a.png" || f.Size != a.Size {
		t.Fatalf("%+v %v", f, err)
	}
	// The marker was made first: an upload still goes.
	rec := r.mustSave(t, document("b"), "text/plain", []byte("x"))
	if err := os.Remove(r.Marker()); err != nil {
		t.Fatal(err)
	}
	if err := r.Missing(t.Context()); !errors.Is(err, ErrMissing) {
		t.Errorf("missing: %v", err)
	}
	if err := r.Intact("alice", rec); !errors.Is(err, ErrMissing) {
		t.Errorf("intact: %v", err)
	}
	other := r.kept(t, "c.txt", "worker", []byte("y"))
	if err := r.store.Remove("alice", other.ID); err != nil {
		t.Fatal(err)
	}
	if f, err := r.Shown(t.Context(), "alice", other); err != nil || f.Gone() || f.Name != "c.txt" {
		t.Errorf("while the store is missing: %+v %v", f, err)
	}
}

// unreadable puts a folder where the file at path is, so that reading it fails,
// also for root. restore undoes it.
func unreadable(t *testing.T, path string) (restore func()) {
	t.Helper()
	aside := path + ".aside"
	if err := errors.Join(os.Rename(path, aside), os.Mkdir(path, 0o700)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := errors.Join(os.Remove(path), os.Rename(aside, path)); err != nil {
			t.Fatal(err)
		}
	}
}

// A file that is there and can't be read, its bytes or its description, gets a
// record all the same: the delivery goes on, and nothing says it is gone.
func TestShownUnreadable(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"bytes", "description"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			a := r.kept(t, "a.png", "worker", pngImage(t, 4, 4))
			_, path, err := r.store.Path("alice", a.ID)
			if err != nil {
				t.Fatal(err)
			}
			if what == "description" {
				path = filepath.Join(filepath.Dir(path), "meta.json")
			}
			restore := unreadable(t, path)
			f, err := r.Shown(t.Context(), "alice", a)
			if err != nil || f.Gone() || f.Name != "a.png" || f.Kind != KindDocument || f.Size != a.Size {
				t.Fatalf("%+v %v", f, err)
			}
			restore()
			if err := r.Intact("alice", f); err != nil {
				t.Errorf("readable again: %v", err)
			}
		})
	}
}

// Wrong bytes or a wrong description are damage; a failed read is not.
func TestIntactDamaged(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	rec := r.mustSave(t, document("a"), "text/plain", []byte("hello"))
	_, path, err := r.store.Path("alice", rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(filepath.Dir(path), "meta.json")
	restore := unreadable(t, meta)
	if err := r.Intact("alice", rec); err == nil || errors.Is(err, ErrDamaged) || errors.Is(err, ErrGone) {
		t.Errorf("a read error: %v", err)
	}
	restore()
	if err := os.WriteFile(path, []byte("hell"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Intact("alice", rec); !errors.Is(err, ErrDamaged) {
		t.Errorf("short bytes: %v", err)
	}
	if err := os.WriteFile(meta, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Intact("alice", rec); !errors.Is(err, ErrDamaged) {
		t.Errorf("a damaged description: %v", err)
	}
}

// While no file should be there and the store can't be marked, there is no
// record: one would make the store count as missing from then on.
func TestShownUnmarked(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"the marker can't be made", "the marker can't be looked at"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			a := r.kept(t, "a.txt", "worker", []byte("x"))
			if what == "the marker can't be made" {
				// A link into a folder that isn't there.
				if err := os.Symlink(filepath.Join(t.TempDir(), "no", "file"), r.Marker()); err != nil {
					t.Fatal(err)
				}
			} else {
				// A file where the store's folder is.
				if err := errors.Join(os.RemoveAll(r.store.Dir), os.WriteFile(r.store.Dir, nil, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			if f, err := r.Shown(t.Context(), "alice", a); !Unmarked(err) {
				t.Errorf("%+v %v", f, err)
			}
		})
	}
}

// A store that is away exactly while the file is looked up, and back before the
// marker is looked at again, loses no file.
func TestOpenAwayForAMoment(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	rec := r.mustSave(t, document("a"), "text/plain", []byte("x"))
	real, away := r.lookup, true
	r.lookup = func(operator, id string) (*os.File, error) {
		if away {
			away = false
			return nil, fs.ErrNotExist
		}
		return real(operator, id)
	}
	_, file, err := r.Open(t.Context(), "alice", rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
}

// A store that is away exactly while a file is looked up loses nothing in
// Shown and Intact either: back for the next look it changes nothing, still
// away it counts as missing.
func TestShownAndIntactAway(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"for a moment", "and stays away"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			// With a record in the log, a store without a marker counts as missing.
			rec := r.mustSave(t, document("a"), "text/plain", []byte("x"))
			a := r.kept(t, "b.txt", "worker", []byte("yz"))
			real, stays := r.lookup, what == "and stays away"
			var away bool
			r.lookup = func(operator, id string) (*os.File, error) {
				if !away {
					return real(operator, id)
				}
				away = false
				if stays {
					if err := os.Remove(r.Marker()); err != nil {
						t.Error(err)
					}
				}
				return nil, fs.ErrNotExist
			}
			away = true
			f, err := r.Shown(t.Context(), "alice", a)
			if err != nil || f.Gone() || f.Name != "b.txt" || f.Size != 2 {
				t.Errorf("shown: %+v %v", f, err)
			}
			if stays {
				if err := os.WriteFile(r.Marker(), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			away = true
			err = r.Intact("alice", rec)
			if stays && !errors.Is(err, ErrMissing) || !stays && err != nil {
				t.Errorf("intact: %v", err)
			}
		})
	}
}
