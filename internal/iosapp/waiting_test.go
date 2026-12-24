package iosapp

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// That a job waits is no note of its progress: its row in the app ends none.
func TestProgressPassesOverAWaitingNote(t *testing.T) {
	p := newProgress(nil)
	p.item(trace.Item{Type: itemNote, Thread: "t1", Data: front.Note{ID: "n1", Waiting: true}})
	p.item(trace.Item{Type: itemNote, Thread: "t1", Data: map[string]any{"id": "n1", "waiting": true}})
	if j := p.jobs["t1"]; j != nil && len(j.notes) != 0 {
		t.Fatalf("notes %v", j.notes)
	}
	p.item(trace.Item{Type: itemNote, Thread: "t1", Data: front.Note{ID: "n2"}})
	if len(p.jobs["t1"].notes) != 1 {
		t.Fatal("the job's news is not counted")
	}
}

// A start stores what the run before didn't, but not that a job waited: by then
// it may be done.
func TestWaitingNoteNotStoredLate(t *testing.T) {
	t.Parallel()
	k := track(t)
	for i, waiting := range []bool{true, false} {
		data := map[string]any{"kind": front.KindSend, "target": front.SourceApp, "re": fmt.Sprint("n-", i), "n": i + 1,
			"text": fmt.Sprint("note ", i)}
		if waiting {
			data["waiting"] = true
		}
		if err := trace.Insert(t.Context(), k.g.cfg.DB, trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "me",
			Span: "turn1", Type: "front.block", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.o.closeDeliveries(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, _, err := k.g.cfg.App.History(t.Context(), "me", applog.QuickChat, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, r := range rows {
		texts = append(texts, r.Text)
	}
	if !slices.Equal(texts, []string{"note 1"}) {
		t.Errorf("rows %q", texts)
	}
}
