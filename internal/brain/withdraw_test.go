package brain

import (
	"fmt"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestWithdrawnQuestionNeverTakesItsDefault: the operator deleted what showed
// the question, so the job is told to drop it.
func TestWithdrawnQuestionNeverTakesItsDefault(t *testing.T) {
	r := newRig(t, Config{})
	r.on("paint the fence", func(_ *testing.T, n int, _ string, call callFunc) {
		if n == 1 {
			call("brain", "ask", map[string]any{"question": "Paint it green?", "default": "paint it green"})
			return
		}
		call("brain", "note", map[string]any{"kind": "tell", "text": "Left it."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "paint the fence"})
	r.sup.Withdraw(r.session(t, "J1").Question.Note)
	r.quiet(t)
	env := r.envelopes("J1")
	got := env[len(env)-1]
	if len(env) != 2 || !strings.Contains(got, "Drop what needed the answer") || strings.Contains(got, "paint it green") {
		t.Errorf("turns = %d: %s", len(env), got)
	}
}

// TestWithdrawnQuestionKeepsTheAnswerInLine: the answer was given before the
// delete and only waits for its turn.
func TestWithdrawnQuestionKeepsTheAnswerInLine(t *testing.T) {
	r := newRig(t, Config{ParallelTurns: 1})
	r.on("paint the fence", func(_ *testing.T, n int, _ string, call callFunc) {
		if n == 1 {
			call("brain", "ask", map[string]any{"question": "Paint it green?"})
			return
		}
		call("brain", "note", map[string]any{"kind": "tell", "text": "Painted."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "paint the fence"})
	note := r.session(t, "J1").Question.Note
	g := newGate(r)
	r.newJob(t, "J2")
	g.next(t)
	r.give(t, said(r, "yes")) // the only turn is taken
	r.sup.Withdraw(note)
	if r.session(t, "J1").Question == nil {
		t.Fatal("closed with its answer in line")
	}
	g.run(t, "J1")
	g.free <- struct{}{}
	r.quiet(t)
	env := r.envelopes("J1")
	if got := env[len(env)-1]; len(env) != 2 || !strings.Contains(got, ">yes<") || strings.Contains(got, "gets no answer") {
		t.Errorf("turns = %d: %s", len(env), got)
	}
	ends := r.of("brain.ask_end")
	if len(ends) != 1 || !strings.Contains(fmt.Sprint(ends[0].Data), "answered") {
		t.Errorf("%v", ends)
	}
}
