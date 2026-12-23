package attachment_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

func TestStore(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	s := attachment.New(t.TempDir())
	s.Now = func() time.Time { return now }
	a, err := s.Save(attachment.Attachment{Operator: "me", Kind: "document", Name: "../../notes.txt", Source: "telegram_chat"}, strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "notes.txt" || a.Size != 5 || !strings.HasPrefix(a.MIME, "text/plain") || !strings.HasPrefix(a.ID, "f-") {
		t.Fatalf("saved %+v", a)
	}
	if !strings.HasPrefix(a.Line(), "[document f-") || !strings.HasSuffix(a.Line(), ": notes.txt, 5 B]") {
		t.Errorf("line %q", a.Line())
	}
	got, f, err := s.Open("me", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	_ = f.Close()
	if string(b) != "hello" || got.ID != a.ID {
		t.Errorf("read %q %+v", b, got)
	}
	for _, c := range [][2]string{{"other", a.ID}, {"me", "f-nope"}, {"me", "../me/" + a.ID}, {"..", a.ID}} {
		if _, err := s.Get(c[0], c[1]); !errors.Is(err, attachment.ErrNotFound) {
			t.Errorf("get %v: %v", c, err)
		}
	}
	p, err := s.Save(attachment.Attachment{Operator: "me", Kind: "photo"}, strings.NewReader("jpeg"))
	if err != nil || p.Name != "photo.jpg" {
		t.Fatalf("a photo without a name: %+v %v", p, err)
	}
	if _, err := s.Save(attachment.Attachment{Operator: "me", Kind: "video"}, io.LimitReader(zeros{}, attachment.MaxSize+1)); !errors.Is(err, attachment.ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	if _, err := s.Save(attachment.Attachment{Operator: "../x"}, strings.NewReader("x")); err == nil {
		t.Error("a bad operator saved")
	}
	n, err := s.Prune(now.Add(time.Second), nil)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	if _, err := s.Get("me", a.ID); err == nil {
		t.Error("still there after the prune")
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUploadSniffs(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	for _, c := range []struct {
		name, declared string
		data           []byte
		mime, kind     string
	}{
		{"shot.png", "image/png", png, "image/png", "photo"},
		{"renamed.txt", "text/plain", png, "image/png", "photo"},
		{"fake.png", "image/png", []byte("<script>alert(1)</script>"), "text/html", "document"},
		{"page.svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "image/svg+xml", "document"},
		{"notes.md", "", []byte("# Notes\n"), "text/markdown", "document"},
		{"report.pdf", "application/octet-stream", []byte("%PDF-1.7\n"), "application/pdf", "document"},
		{"blob", "", []byte{0, 1, 2, 3}, "application/octet-stream", "document"},
	} {
		s := attachment.New(t.TempDir())
		a, err := s.Upload(attachment.Attachment{Operator: "me", Name: c.name, MIME: c.declared, Source: "web_chat"}, bytes.NewReader(c.data))
		if err != nil {
			t.Fatal(err)
		}
		if a.MIME != c.mime || a.Kind != c.kind || a.Size != int64(len(c.data)) {
			t.Errorf("%s: %s %s %d, want %s %s", c.name, a.MIME, a.Kind, a.Size, c.mime, c.kind)
		}
	}
}
