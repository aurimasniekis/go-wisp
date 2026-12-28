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
// brain as arrived, as a question is. Once the question it reminds of was
// answered or ran out, finding it stored reports nothing.
func TestReminderStoredLate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		expires        time.Duration // of the question
		answered, open bool
	}{
		{"open", time.Hour, false, true},
		{"answered", time.Hour, true, false},
		{"ran out", -time.Hour, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := track(t)
			item := func(typ string, data map[string]any) {
				t.Helper()
				if err := trace.Insert(t.Context(), k.g.cfg.DB, trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: "me",
					Type: typ, Data: data}); err != nil {
					t.Fatal(err)
				}
			}
			item("brain.note", map[string]any{"ID": "n-1", "Kind": front.NoteAsk, "Expires": time.Now().Add(tc.expires)})
			item("brain.note", map[string]any{"ID": "n-2", "Kind": front.NoteTell, "Reminds": "n-1"})
			if tc.answered {
				item("brain.ask_end", map[string]any{"note": "n-1", "outcome": "answered"})
			}
			d := delivery{Delivery: front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n-2", Note: true, N: 1,
				Text: "This question is still open."}, turn: "turn1"}
			for range 2 { // the second finds it stored
				if err := k.o.storeLate(t.Context(), d); err != nil {
					t.Fatal(err)
				}
			}
			want := []shown{{"n-2", front.SourceApp, true}}
			if tc.open {
				want = append(want, shown{"n-2", front.SourceApp, false})
			}
			if !slices.Equal(k.o.reports, want) {
				t.Errorf("reports %v, want %v", k.o.reports, want)
			}
		})
	}
}
