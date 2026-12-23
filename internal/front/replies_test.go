package front_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestReplyShown: with two questions open, a bare "yes" sent as a reply says
// which job's question it answers.
func TestReplyShown(t *testing.T) {
	t.Parallel()
	long := "Send the invoice\nto \"Tom\" <now>? " + strings.Repeat("ą", 200)
	f, s, _ := newFront(t, front.Declared,
		`<send to="web_chat" re="n1">Delete it?</send><send to="web_chat" re="n2">Send it?</send>`,
		`<reply to="web_chat" re="m1">Okay.</reply><task re="m1" thread="t1">yes</task>`,
		`<reply to="web_chat" re="m2">Okay.</reply><reply to="web_chat" re="m3">Okay.</reply><reply to="web_chat" re="m4">Okay.</reply>`,
	)
	if _, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{
		{ID: "q-a", Thread: "job-a", Kind: front.NoteAsk, Text: "Delete the old site?", At: at},
		{ID: "q-b", Thread: "job-b", Kind: front.NoteAsk, Text: long, At: at},
	}}); err != nil {
		t.Fatal(err)
	}
	reply := func(id, to string) front.Msg {
		m := msg(id, "web_chat", "yes")
		m.ReplyTo = to
		return m
	}
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{reply("w1", "q-a")}})
	if err != nil {
		t.Fatal(err)
	}
	want := `<msg id="m1" source="web_chat" at="09:30:00" reply_thread="t1" reply_kind="ask" reply_text="Delete the old site?">yes</msg>`
	if !strings.Contains(s.last(), want) {
		t.Errorf("envelope misses %s:\n%s", want, s.last())
	}
	if len(out.Tasks) != 1 || out.Tasks[0].Thread != "job-a" || out.Tasks[0].ReplyTo != "q-a" {
		t.Errorf("tasks %+v", out.Tasks)
	}

	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{reply("w2", "q-b"), reply("w3", "tg-7"), reply("w4", "")}}); err != nil {
		t.Fatal(err)
	}
	short := "Send the invoice to 'Tom' &lt;now&gt;? "
	short += strings.Repeat("ą", 100-len([]rune(`Send the invoice to "Tom" <now>? `))) + "…"
	for _, want := range []string{
		`reply_thread="t2" reply_kind="ask" reply_text="` + short + `">yes</msg>`,
		`<msg id="m3" source="web_chat" at="09:30:00" reply="unknown">yes</msg>`,
		`<msg id="m4" source="web_chat" at="09:30:00">yes</msg>`,
	} {
		if !strings.Contains(s.last(), want) {
			t.Errorf("envelope misses %s:\n%s", want, s.last())
		}
	}
}
