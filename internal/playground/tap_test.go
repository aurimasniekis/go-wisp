package playground

import (
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func TestBrainTap(t *testing.T) {
	mem := &trace.Mem{}
	l := &opLog{wake: make(chan struct{})}
	tap := brainTap{next: mem, log: l}
	for _, typ := range []string{"front.turn", "brain.wake", "brain.turn", "brain.route", "brain.tool_call", "brain.note"} {
		tap.Emit(trace.Item{Type: typ, Thread: "th1"})
	}
	if n := len(mem.Items()); n != 6 {
		t.Errorf("passed on %d items, want 6", n)
	}
	evs, _ := l.after(0)
	var got []string
	for _, ev := range evs {
		if ev.Kind != "brain" || ev.Item == nil || ev.Item.Thread != "th1" {
			t.Errorf("event: %+v", ev)
		}
		got = append(got, ev.Item.Type)
	}
	if len(got) != 3 || got[0] != "brain.wake" || got[1] != "brain.tool_call" || got[2] != "brain.note" {
		t.Errorf("logged %v, want the wake, the tool call and the note", got)
	}
}
