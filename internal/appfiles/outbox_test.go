package appfiles

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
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
