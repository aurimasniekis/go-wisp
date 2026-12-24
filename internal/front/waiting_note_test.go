package front_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// The word that a job waits is marked in the envelope, is said in a call that
// is on, never rings, and is dropped once the job no longer waits.
func TestWaitingNote(t *testing.T) {
	t.Parallel()
	waiting := func(withdrawn *bool) front.Note {
		return front.Note{ID: "note-1", Thread: "job-1", Kind: front.NoteTell, Text: "It waits.", At: at, Waiting: true,
			Withdrawn: func() bool { return *withdrawn }}
	}

	t.Run("spoken in a call", func(t *testing.T) {
		t.Parallel()
		f, s, mem := newFront(t, front.Declared, `<send to="telegram_call" re="n1">That has to wait a moment.</send>`)
		out, err := f.Handle(t.Context(), front.Input{Live: map[string]bool{"telegram_call": true}, Notes: []front.Note{waiting(new(bool))}})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Deliveries) != 1 || out.Deliveries[0].Target != "telegram_call" || !out.Deliveries[0].Spoken {
			t.Fatalf("output %+v", out)
		}
		if !strings.Contains(s.last(), `urgency="normal" waiting="yes"`) {
			t.Errorf("envelope:\n%s", s.last())
		}
		// Both items say so: the app's progress and its start go by it.
		marked := map[string]any{}
		for _, it := range mem.Items() {
			if data, ok := it.Data.(map[string]any); ok && data["waiting"] == true {
				marked[it.Type] = true
			}
		}
		if marked["brain.note"] != true || marked["front.block"] != true {
			t.Errorf("items marked as waiting: %v", marked)
		}
	})

	t.Run("no reason to ring", func(t *testing.T) {
		t.Parallel()
		a := `<call to="telegram_call" re="n1">It waits.</call>`
		f, _, _ := newFront(t, front.Declared, a, a, a, a)
		out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{waiting(new(bool))}})
		if err != nil {
			t.Fatal(err, out.Problems)
		}
		if len(out.Deliveries) != 1 || out.Deliveries[0].Kind != front.KindSend || out.Deliveries[0].Target != "telegram_chat" {
			t.Fatalf("output %+v", out)
		}
	})

	t.Run("withdrawn before the turn", func(t *testing.T) {
		t.Parallel()
		f, s, _ := newFront(t, front.Declared)
		gone := true
		out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{waiting(&gone)}})
		if err != nil || len(out.Deliveries) != 0 || len(s.sent) != 0 {
			t.Fatalf("%v, output %+v, sent %q", err, out, s.sent)
		}
	})

	t.Run("withdrawn during the turn", func(t *testing.T) {
		t.Parallel()
		f, _, _ := newFront(t, front.Declared, `<send to="telegram_chat" re="n1">It waits.</send>`)
		asked := 0
		n := waiting(new(bool))
		n.Withdrawn = func() bool { asked++; return asked > 1 } // not yet as the turn begins
		out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{n}})
		if err != nil || len(out.Deliveries) != 0 {
			t.Fatalf("%v, output %+v", err, out)
		}
	})
}
