package front_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestNoteFiles: a note's files go with the Front's first written delivery
// for it; a note answered by a call alone sends them on their own, in the
// call's chat.
func TestNoteFiles(t *testing.T) {
	t.Parallel()
	chart := attachment.Attachment{ID: "f-1", Kind: "photo", Name: "chart.png", MIME: "image/png", Size: 2048}
	report := attachment.Attachment{ID: "f-2", Kind: "document", Name: "report.pdf", MIME: "application/pdf", Size: 9000}
	f, s, mem := newFront(t, front.Declared,
		`<send to="telegram_chat" re="n1">Here's the chart.</send><send to="telegram_chat" re="n1">And a second line.</send>`+
			`<call via="telegram_call" re="n2">The report is ready, I put it in the chat.</call>`)
	out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{
		{ID: "x1", Kind: front.NoteTell, Text: "The sales chart is done.", Files: []attachment.Attachment{chart}, At: at},
		{ID: "x2", Kind: front.NoteCall, Urgency: "high", Text: "The report is ready.", Files: []attachment.Attachment{report}, At: at},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.last(), `files="chart.png (photo)"`) || !strings.Contains(s.last(), `files="report.pdf (document)"`) {
		t.Errorf("the envelope should name the notes' files:\n%s", s.last())
	}
	if len(out.Deliveries) != 4 {
		t.Fatalf("deliveries: %+v", out.Deliveries)
	}
	if d := out.Deliveries[0]; len(d.Files) != 1 || d.Files[0].ID != "f-1" || d.Text != "Here's the chart." {
		t.Errorf("the first send should carry the chart: %+v", d)
	}
	if d := out.Deliveries[1]; len(d.Files) != 0 {
		t.Errorf("the files go once: %+v", d)
	}
	if d := out.Deliveries[2]; d.Kind != front.KindCall || len(d.Files) != 0 {
		t.Errorf("a call carries no files: %+v", d)
	}
	if d := out.Deliveries[3]; d.Kind != front.KindSend || d.Target != "telegram_chat" || d.Text != "" || len(d.Files) != 1 || d.Files[0].ID != "f-2" || d.Re != "x2" {
		t.Errorf("the report should follow in the chat on its own: %+v", d)
	}
	if !strings.Contains(strings.Join(mem.Types(), " "), "runtime.guard") {
		t.Errorf("the files sent on their own should be recorded: %v", mem.Types())
	}
}
