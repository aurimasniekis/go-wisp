package iosapp

import (
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// TestBlocksSeenTogether: a note that is answered on Telegram first and in the
// app second still has its row to come. The blocks of a turn are written
// together, and are read so.
func TestBlocksSeenTogether(t *testing.T) {
	t.Parallel()
	k := track(t)
	p := working(k)
	k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
	k.open(ProgressNoteReceived)
	batch := []trace.Item{block("n1", front.KindSend, "telegram_chat"), block("n1", front.KindSend, front.SourceApp)}
	for i := range batch {
		batch[i].Trace = "me"
	}
	if err := trace.EmitAll(k.g.Items(&trace.Mem{}), batch)(t.Context()); err != nil {
		t.Fatal(err)
	}
	if q := k.open(ProgressNoteReceived); q.ID != p.ID {
		t.Fatalf("progress %+v, was %+v", q, p)
	}
}
