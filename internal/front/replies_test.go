package front_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// replyFront is a Front that finds the notes in stored.
func replyFront(t *testing.T, stored map[string]front.Note, now *time.Time, answers ...string) (*front.Front, *script) {
	t.Helper()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{answers: answers}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Now: func() time.Time { return *now },
		FindNote: func(ctx context.Context, id string) (front.Note, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("the lookup of a note has no time limit")
			}
			if id == "broken" {
				return front.Note{}, errors.New("no database")
			}
			return stored[id], nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	return f, s
}

func replyMsg(id, to string) front.Msg {
	m := msg(id, "web_chat", "yes")
	m.ReplyTo = to
	return m
}

func contains(t *testing.T, env string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(env, want) {
			t.Errorf("envelope misses %s:\n%s", want, env)
		}
	}
}

// TestReplyShown: with two questions open, a bare "yes" sent as a reply says
// which job's question it answers.
func TestReplyShown(t *testing.T) {
	t.Parallel()
	long := "Send the invoice\nto \"Tom\" <now>? " + strings.Repeat("ą", 200)
	notes := []front.Note{
		{ID: "q-a", Thread: "job-a", Kind: front.NoteAsk, Text: "Delete the old site?", At: at, Expires: at.Add(time.Hour)},
		{ID: "q-b", Thread: "job-b", Kind: front.NoteAsk, Text: long, At: at},
	}
	stored := map[string]front.Note{notes[0].ID: notes[0], notes[1].ID: notes[1]}
	now := at
	f, s := replyFront(t, stored, &now,
		`<send to="web_chat" re="n1">Delete it?</send><send to="web_chat" re="n2">Send it?</send>`,
		`<reply to="web_chat" re="m1">Okay.</reply><task re="m1" thread="t1">yes</task>`,
		`<reply to="web_chat" re="m2">Okay.</reply><reply to="web_chat" re="m3">Okay.</reply><reply to="web_chat" re="m4">Okay.</reply><reply to="web_chat" re="m5">Okay.</reply>`,
	)
	if _, err := f.Handle(t.Context(), front.Input{Notes: notes}); err != nil {
		t.Fatal(err)
	}
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{replyMsg("w1", "q-a")}})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, s.last(), `<msg id="m1" source="web_chat" at="09:30:00" reply_thread="t1" reply_kind="ask" reply_text="Delete the old site?">yes</msg>`)
	if len(out.Tasks) != 1 || out.Tasks[0].Thread != "job-a" || out.Tasks[0].ReplyTo != "q-a" {
		t.Errorf("tasks %+v", out.Tasks)
	}

	in := front.Input{Msgs: []front.Msg{replyMsg("w2", "q-b"), replyMsg("w3", "tg-7"), replyMsg("w4", ""), replyMsg("w5", "broken")}}
	if _, err := f.Handle(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	short := "Send the invoice to 'Tom' &lt;now&gt;? "
	short += strings.Repeat("ą", 100-len([]rune(`Send the invoice to "Tom" <now>? `))) + "…"
	contains(t, s.last(),
		`reply_thread="t2" reply_kind="ask" reply_text="`+short+`">yes</msg>`,
		`<msg id="m3" source="web_chat" at="09:30:00" reply="unknown">yes</msg>`,
		`<msg id="m4" source="web_chat" at="09:30:00">yes</msg>`,
		`<msg id="m5" source="web_chat" at="09:30:00" reply="unknown">yes</msg>`)
}

// TestReplyNewFront: a Front that was never given the note (after a restart
// or a settings change) still shows it, and its job can be given the answer.
// A question that ran out says so, one whose time has only passed (it may have
// been answered, or be held open) does not, and a note without a job names
// none.
func TestReplyNewFront(t *testing.T) {
	t.Parallel()
	stored := map[string]front.Note{
		"q":    {ID: "q", Thread: "job-a", Kind: front.NoteAsk, Text: "Delete the old site?", Expires: at, Expired: true},
		"late": {ID: "late", Kind: front.NoteAsk, Text: "Which milk?", Expires: at.Add(-time.Hour)},
		"news": {ID: "news", Kind: front.NoteTell, Text: "The backup finished."},
	}
	now := at
	f, s := replyFront(t, stored, &now,
		`<reply to="web_chat" re="m1">Okay.</reply><task re="m1" thread="t1">yes</task><reply to="web_chat" re="m2">Okay.</reply><reply to="web_chat" re="m3">Okay.</reply>`)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{replyMsg("w1", "q"), replyMsg("w2", "news"), replyMsg("w3", "late")}})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, s.last(),
		`reply_thread="t1" reply_kind="ask" reply_text="Delete the old site?" reply_expired="yes">yes</msg>`,
		`<msg id="m2" source="web_chat" at="09:30:00" reply_kind="tell" reply_text="The backup finished.">yes</msg>`,
		`<msg id="m3" source="web_chat" at="09:30:00" reply_kind="ask" reply_text="Which milk?">yes</msg>`)
	if !slices.ContainsFunc(out.Tasks, func(t front.Task) bool { return t.Thread == "job-a" && t.ReplyTo == "q" }) {
		t.Errorf("tasks %+v", out.Tasks)
	}
}

// TestReplyNewSession: a reply after an idle session was replaced shows the
// note too.
func TestReplyNewSession(t *testing.T) {
	t.Parallel()
	q := front.Note{ID: "q", Thread: "job-a", Kind: front.NoteAsk, Text: "Delete the old site?", At: at}
	now := at
	f, s := replyFront(t, map[string]front.Note{"q": q}, &now,
		`<send to="web_chat" re="n1">Delete it?</send>`, `<reply to="web_chat" re="m1">Okay.</reply>`)
	if _, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{q}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Minute)
	if ok, err := f.Recycle(t.Context()); !ok || err != nil {
		t.Fatalf("recycle: %v %v", ok, err)
	}
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{replyMsg("w1", "q")}}); err != nil {
		t.Fatal(err)
	}
	contains(t, s.last(), `reply_thread="t1" reply_kind="ask" reply_text="Delete the old site?">yes</msg>`)
}

// TestForwarded: a forwarded message is marked for the session, and its task
// and its item keep who it is from.
func TestForwarded(t *testing.T) {
	f, s, mem := newFront(t, front.Declared, `<reply to="web_chat" re="m1">On it.</reply><task re="m1">deploy</task>`)
	m := msg("w1", "web_chat", "yes")
	m.Forwarded, m.ByOther = true, true
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{m}})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, s.last(), `<msg id="m1" source="web_chat" at="09:30:00" forwarded="yes">yes</msg>`)
	if len(out.Tasks) != 1 || !out.Tasks[0].Forwarded || !out.Tasks[0].ByOther {
		t.Errorf("tasks = %+v", out.Tasks)
	}
	for _, it := range mem.Items() {
		if it.Type == "operator.message" {
			raw, err := json.Marshal(it.Data)
			if err != nil {
				t.Fatal(err)
			}
			contains(t, string(raw), `"forwarded":true`, `"by_other":true`)
		}
	}
}

// TestElsewhere: the session hears once, with its next turn, that a text of its
// own arrived on another source.
func TestElsewhere(t *testing.T) {
	f, s, _ := newFront(t, front.Declared, `<reply to="web_chat" re="m1">Hi.</reply>`, `<reply to="web_chat" re="m2">Hi.</reply>`)
	f.Elsewhere("It is <done>.", "telegram_chat", "web_chat")
	for i, id := range []string{"w1", "w2"} {
		if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg(id, "web_chat", "hello")}}); err != nil {
			t.Fatal(err)
		}
		line := `<arrived source="web_chat" instead_of="telegram_chat">It is &lt;done&gt;.</arrived>`
		if got := strings.Contains(s.last(), line); got != (i == 0) {
			t.Errorf("turn %d: %s", i+1, s.last())
		}
	}
}
