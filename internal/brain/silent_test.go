package brain

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// failTurns fails the next n turns of the brain's sessions.
func (r *rig) failTurns(n int) {
	r.eng.mu.Lock()
	r.eng.errs = n
	r.eng.mu.Unlock()
}

// failThisTurn fails the running turn once its script has run.
func (r *rig) failThisTurn() {
	r.eng.mu.Lock()
	r.eng.failAfter = true
	r.eng.mu.Unlock()
}

// TestExpiredQuestionTurnFails: the operator was promised the default, so when
// the turn that is to go with it fails, they hear of it, once.
func TestExpiredQuestionTurnFails(t *testing.T) {
	ask := func(t *testing.T) *rig {
		r := newRig(t, Config{})
		r.on("book a table", func(_ *testing.T, _ int, text string, call func(string, string, map[string]any) string) {
			switch {
			case strings.Contains(text, `origin="rescue"`):
				if !strings.Contains(text, "No answer by") {
					t.Errorf("the rescue does not say what the turn was for: %q", text)
				}
				call("brain", "note", map[string]any{"kind": "tell", "text": "Booked for seven."})
			case !strings.Contains(text, "No answer by"):
				call("brain", "ask", map[string]any{"question": "Seven or eight?", "default": "seven", "wait_minutes": 10})
			}
		})
		r.task(t, front.Task{Thread: "J1", New: true, Text: "book a table"})
		return r
	}
	for _, tc := range []struct {
		name  string
		fails int
		want  string
	}{
		{"once", 1, "Booked for seven."},
		{"the rescue too", 2, "stopped without a result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ask(t)
			r.failTurns(tc.fails)
			r.advance(t, 10*time.Minute)
			r.advance(t, 24*time.Hour)
			if n := r.Notes(); len(n) != 2 || !strings.Contains(n[1].Text, tc.want) {
				t.Fatalf("notes = %+v", n)
			}
		})
	}
	// A start that fails is retried as before, with one note at the end.
	t.Run("the start", func(t *testing.T) {
		r := ask(t)
		r.failStarts(-1)
		r.advance(t, 10*time.Minute)
		giveUp(t, r)
		r.advance(t, 24*time.Hour)
		if n := r.Notes(); len(n) != 2 || !strings.Contains(n[1].Text, "Seven or eight?") {
			t.Fatalf("notes = %+v", n)
		}
	})
}

// TestWithdrawnNoteIsNoAnswer: a note that stuck withdrew told the operator
// nothing, so a turn that fails after it is rescued; one that said it again is
// not.
func TestWithdrawnNoteIsNoAnswer(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after bool // an urgent note, sent at once, before; a note after
		turns         int
		notes         []string
	}{
		{"withdrawn", false, false, 2, []string{"All done."}},
		{"said again", false, true, 1, []string{"It works now."}},
		{"told before", true, false, 1, []string{"Look now."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, Config{})
			r.eng.answers = map[string]string{"<problem>": "Try the other one."}
			r.on("fix it", func(_ *testing.T, _ int, text string, call func(string, string, map[string]any) string) {
				if strings.Contains(text, `origin="rescue"`) {
					call("brain", "note", map[string]any{"kind": "tell", "text": "All done."})
					return
				}
				if tc.before {
					call("brain", "note", map[string]any{"kind": "tell", "urgency": "high", "text": "Look now."})
				}
				call("brain", "note", map[string]any{"kind": "tell", "text": "I can't."})
				call("brain", "note", map[string]any{"kind": "tell", "text": "Really."})
				call("brain", "stuck", map[string]any{"problem": "it fails"})
				if tc.after {
					call("brain", "note", map[string]any{"kind": "tell", "text": "It works now."})
				}
				r.failThisTurn()
			})
			r.task(t, front.Task{Thread: "J1", New: true, Text: "fix it"})
			var got []string
			for _, n := range r.Notes() {
				got = append(got, n.Text)
			}
			if len(r.envelopes("J1")) != tc.turns || strings.Join(got, "|") != strings.Join(tc.notes, "|") {
				t.Fatalf("notes = %q, turns = %q", got, r.envelopes("J1"))
			}
		})
	}
}
