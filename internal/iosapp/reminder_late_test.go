package iosapp

import (
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// TestReminderStoredLate: the note that says that a question is still open,
// stored after its delivery or found stored by a later start, is reported to the
// brain as arrived, as a question is.
func TestReminderStoredLate(t *testing.T) {
	t.Parallel()
	k := track(t)
	if err := trace.Insert(t.Context(), k.g.cfg.DB, trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "me",
		Type: "brain.note", Data: map[string]any{"ID": "n-2", "Kind": front.NoteTell, "Reminds": "n-1"}}); err != nil {
		t.Fatal(err)
	}
	d := delivery{Delivery: front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n-2", Note: true, N: 1,
		Text: "This question is still open."}, turn: "turn1"}
	for range 2 { // the second finds it stored
		if err := k.o.storeLate(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"n-2"}; !slices.Equal(k.o.late, want) || !slices.Equal(k.o.there, want) {
		t.Errorf("shown late %v, seen %v", k.o.late, k.o.there)
	}
}
