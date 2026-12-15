package brain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/worker"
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

// TestShareFiles: a session keeps a file from its worker's folder and sends
// it with a note; nothing outside the folder can be kept; files go to a
// running worker with worker_send.
func TestShareFiles(t *testing.T) {
	store := attachment.New(t.TempDir())
	fw := newFakeWorkers()
	fw.dir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(fw.dir, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"
	if err := os.WriteFile(filepath.Join(fw.dir, "out", "chart.png"), []byte(png), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("not for the operator"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(fw.dir, "out", "link.txt")); err != nil {
		t.Fatal(err)
	}
	sent, err := store.Save(attachment.Attachment{Operator: "op1", Kind: "document", Name: "brief.txt", MIME: "text/plain"}, strings.NewReader("the brief"))
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, Config{Workers: fw, Attachments: store})
	var kept string
	r.on("chart", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		call("brain", "start_worker", map[string]any{"goal": "Draw the sales chart."})
		for _, bad := range []string{"../secret.txt", "out/link.txt", "/etc/hosts", "out", "out/none.png"} {
			if out := call("brain", "share_file", map[string]any{"worker": "w-1", "path": bad}); !strings.HasPrefix(out, "ERROR") {
				t.Errorf("share_file %s = %s", bad, out)
			}
		}
		out := call("brain", "share_file", map[string]any{"worker": "w-1", "path": "out/chart.png"})
		if !strings.HasPrefix(out, "Kept as f-") || !strings.Contains(out, "chart.png, photo") {
			t.Fatalf("share_file = %s", out)
		}
		kept = strings.TrimSuffix(strings.Fields(out)[2], ":")
		if out := call("brain", "note", map[string]any{"kind": "hold", "text": "x", "files": []string{kept}}); !strings.HasPrefix(out, "ERROR") {
			t.Errorf("files on a hold note = %s", out)
		}
		if out := call("brain", "note", map[string]any{"kind": "tell", "text": "The chart is done.", "files": []string{kept, "f-nope"}}); !strings.HasPrefix(out, "ERROR") {
			t.Errorf("an unknown file = %s", out)
		}
		if out := call("brain", "note", map[string]any{"kind": "tell", "text": "The chart is done.", "files": []string{kept}}); !strings.Contains(out, "1 file") {
			t.Errorf("note = %s", out)
		}
		if out := call("brain", "worker_send", map[string]any{"worker": "w-1", "text": "Use this brief too.", "attachments": []string{sent.ID}}); strings.HasPrefix(out, "ERROR") {
			t.Errorf("worker_send = %s", out)
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "make me the chart"})
	n := r.Notes()
	if len(n) != 1 || len(n[0].Files) != 1 || n[0].Files[0].ID != kept || n[0].Files[0].Kind != "photo" || n[0].Files[0].Source != "worker" {
		t.Fatalf("notes = %+v", n)
	}
	if b, err := os.ReadFile(filepath.Join(fw.dir, "attachments", "brief.txt")); err != nil || string(b) != "the brief" {
		t.Errorf("the worker's file: %q %v", b, err)
	}
	if len(fw.sent) != 1 || !strings.Contains(fw.sent[0], "Files for you: attachments/brief.txt") {
		t.Errorf("sent = %v", fw.sent)
	}
}

// TestWorkerReport: a worker's result wakes its session once, with the
// text and its files kept for note's files; the turn it then ends wakes
// nobody.
func TestWorkerReport(t *testing.T) {
	store := attachment.New(t.TempDir())
	fw := newFakeWorkers()
	fw.dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(fw.dir, "menu.png"), []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, Config{Workers: fw, Attachments: store})
	var woke string
	r.on("find the lunch menu", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		if n == 1 {
			call("brain", "start_worker", map[string]any{"goal": "Find today's lunch menu."})
			return
		}
		woke = text
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "find the lunch menu"})
	fw.mu.Lock()
	in, fn := *fw.ws["w-1"], fw.fn
	fw.mu.Unlock()
	fn(worker.Event{Kind: worker.EventReport, Worker: in, Report: &worker.Report{Kind: worker.ReportResult, Text: "Cepelinai 7.90", Files: []string{"menu.png"}}})
	r.quiet(t)
	fw.event(worker.EventTurn, "w-1", func(in *worker.Info) { in.Turn = 1 })
	r.quiet(t)
	if !strings.Contains(woke, "reported its result") || !strings.Contains(woke, "Cepelinai 7.90") || !strings.Contains(woke, "(menu.png, ") {
		t.Errorf("the wake misses the result or its file:\n%s", woke)
	}
	var wakes int
	for _, it := range r.of("brain.wake") {
		if data(t, it)["origin"] == OriginWorker {
			wakes++
		}
	}
	if wakes != 1 {
		t.Errorf("%d worker wakes, want 1 (the turn after the report wakes nobody)", wakes)
	}
}
