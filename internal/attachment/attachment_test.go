package attachment_test

import (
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
	n, err := s.Prune(now.Add(time.Second))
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
