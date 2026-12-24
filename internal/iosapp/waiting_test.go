package iosapp

import (
	"testing"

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
