package brain

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

func TestAttachments(t *testing.T) {
	store := attachment.New(t.TempDir())
	save := func(op, kind, name, mime, body string) attachment.Attachment {
		a, err := store.Save(attachment.Attachment{Operator: op, Kind: kind, Name: name, MIME: mime}, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	photo := save("op1", "photo", "", "image/png", "\x89PNG fake")
	notes := save("op1", "document", "notes.md", "text/markdown", "# Shopping\n- milk")
	pdf := save("op1", "document", "invoice.pdf", "application/pdf", "%PDF")
	theirs := save("op2", "document", "secret.txt", "text/plain", "not yours")
	fw := newFakeWorkers()
	r := newRig(t, Config{Workers: fw, Attachments: store})
	r.on("look", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if out := call("brain", "attachment", map[string]any{"id": photo.ID}); !strings.Contains(out, `photo "photo.png"`) || !strings.Contains(out, "<image image/png, 9 bytes>") {
			t.Errorf("photo = %s", out)
		}
		if out := call("brain", "attachment", map[string]any{"id": notes.ID}); !strings.Contains(out, "- milk") {
			t.Errorf("text = %s", out)
		}
		if out := call("brain", "attachment", map[string]any{"id": pdf.ID}); !strings.Contains(out, "give it to a worker") {
			t.Errorf("pdf = %s", out)
		}
		if out := call("brain", "attachment", map[string]any{"id": theirs.ID}); !strings.HasPrefix(out, "ERROR") {
			t.Errorf("another operator's file = %s", out)
		}
		if out := call("brain", "start_worker", map[string]any{"goal": "Sum the invoice.", "attachments": []string{pdf.ID}}); !strings.Contains(out, `"worker":"w-1"`) {
			t.Errorf("start_worker = %s", out)
		}
		if out := call("brain", "start_worker", map[string]any{"goal": "x", "attachments": []string{theirs.ID}}); !strings.HasPrefix(out, "ERROR") {
			t.Errorf("start_worker with another's file = %s", out)
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "look at what I sent"})
	if len(fw.files) != 1 || fw.files[0].Name != "invoice.pdf" || !strings.HasSuffix(fw.files[0].Path, "/invoice.pdf") {
		t.Fatalf("worker files = %+v", fw.files)
	}
}
