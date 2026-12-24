package front_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// TestHome: what the app asked is answered in the app, and nothing else goes
// there.
func TestHome(t *testing.T) {
	t.Parallel()
	app, web := msg("app-1", front.SourceApp, "when is it?"), msg("w-1", "web_chat", "send it to my phone")
	asked := msg("app-1", front.SourceApp, "send it to my Telegram")
	note := front.Note{ID: "note-1", Thread: "job-1", Kind: front.NoteTell, Text: "Done.", At: at}
	question := front.Note{ID: "note-1", Thread: "job-1", Kind: front.NoteAsk, Text: "Delete it?", At: at}
	for _, tc := range []struct {
		name   string
		msg    *front.Msg
		note   *front.Note
		status front.Status
		answer string
		want   []string // kind and target of each delivery
	}{
		{"a reply", &app, nil, nil, `<reply to="ios_client" re="m1">At ten.</reply>`, []string{"reply ios_client"}},
		{"a reply elsewhere", &app, nil, nil, `<reply to="telegram_chat" re="m1">At ten.</reply>`, []string{"reply ios_client"}},
		{"a send elsewhere", &app, nil, nil, `<reply to="ios_client" re="m1">At ten.</reply><send to="web_chat" re="m1">More.</send>`,
			[]string{"reply ios_client", "send ios_client"}},
		{"Telegram, not asked for", &app, nil, nil, `<reply to="ios_client" re="m1">At ten.</reply><send to="telegram_chat" re="m1">More.</send>`,
			[]string{"reply ios_client", "send ios_client"}},
		{"Telegram, asked for", &asked, nil, nil, `<reply to="ios_client" re="m1">Sent.</reply><send to="telegram_chat" re="m1">The plan.</send>`,
			[]string{"reply ios_client", "send telegram_chat"}},
		{"Telegram, without a reply", &asked, nil, nil, `<send to="telegram_chat" re="m1">The plan.</send>`, []string{"send ios_client"}},
		{"a call", &app, nil, nil, `<reply to="ios_client" re="m1">Calling.</reply><call to="telegram_call" re="m1">Hi.</call>`,
			[]string{"reply ios_client", "call telegram_call"}},
		{"a call that would disturb", &app, nil, front.Status{"activity": "in_meeting"},
			`<reply to="ios_client" re="m1">Later.</reply><call to="telegram_call" re="m1">Hi.</call>`, []string{"reply ios_client", "send ios_client"}},
		{"from the web chat to the app", &web, nil, nil, `<reply to="web_chat" re="m1">Yes.</reply><send to="ios_client" re="m1">It.</send>`,
			[]string{"reply web_chat", "send web_chat"}},
		{"news to the app", nil, &note, nil, `<send to="ios_client" re="n1">Done.</send>`, []string{"send telegram_chat"}},
		{"news to the app's voice", nil, &note, nil, `<send to="ios_client_voice" re="n1">Done.</send>`, []string{"send telegram_chat"}},
		{"a question to the app", nil, &question, nil, `<send to="ios_client" re="n1">Delete it?</send>`, []string{"send telegram_chat"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, _ := newFront(t, front.Declared, tc.answer, tc.answer, tc.answer, tc.answer)
			in := front.Input{Status: tc.status}
			if tc.msg != nil {
				in.Msgs = []front.Msg{*tc.msg}
			} else {
				in.Notes = []front.Note{*tc.note}
			}
			out, err := f.Handle(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for i, d := range out.Deliveries {
				got = append(got, d.Kind+" "+d.Target)
				if d.N != i+1 {
					t.Errorf("delivery %d has the number %d", i+1, d.N)
				}
				if home := d.Kind == front.KindCall; home != (d.Home != "") {
					t.Errorf("%s: home %q", d.Kind, d.Home)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("delivered %q, want %q (problems %q)", got, tc.want, out.Problems)
			}
		})
	}
}

// A setup that names the app for news sends it there.
func TestNewsToTheAppBySetup(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera"}}
	d.Catalog.Settings.QuietTo = front.SourceApp
	d.Catalog.Settings.NoteRoutes = nil
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{answers: []string{`<send to="ios_client" re="n1">Done.</send>`}}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start})
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "note-1", Kind: front.NoteTell, Text: "Done.", At: at}}})
	if err != nil || len(out.Deliveries) != 1 || out.Deliveries[0].Target != front.SourceApp {
		t.Errorf("%+v, %v", out.Deliveries, err)
	}
}

// TestJobAskedInTheApp: the notes of a job with a home go there whatever the
// model says, and a question, and word that it is still open, goes nowhere else.
func TestJobAskedInTheApp(t *testing.T) {
	t.Parallel()
	note := front.Note{ID: "note-1", Thread: "job-1", Kind: front.NoteTell, Text: "Done.", At: at}
	question := front.Note{ID: "note-1", Thread: "job-1", Kind: front.NoteAsk, Text: "Delete it?", At: at}
	urgent := question
	urgent.Urgency = "high"
	open := note
	open.Reminds = "note-0"
	waiting := note
	waiting.Waiting = true
	filed := note
	filed.Files = []attachment.Attachment{{ID: "f-1", Name: "plan.pdf"}}
	const app, voice, telegram = front.SourceApp, front.SourceAppVoice, "telegram_chat"
	for _, tc := range []struct {
		name    string
		home    string
		err     error
		note    front.Note
		status  front.Status
		without bool // the setup has no source of the app
		answer  string
		want    []string // kind and target, and what else there is to the delivery
	}{
		{name: "news", home: app, note: note, answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send ios_client"}},
		{name: "already for the app", home: app, note: note, answer: `<send to="ios_client" re="n1">Done.</send>`, want: []string{"send ios_client"}},
		{name: "asked by voice", home: voice, note: note, answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send ios_client_voice"}},
		{name: "asked by voice, busy", home: voice, note: note, status: front.Status{"activity": "in_meeting"},
			answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send ios_client"}},
		{name: "a call", home: voice, note: note, answer: `<call to="telegram_call" re="n1">Done.</call>`, want: []string{"call telegram_call home=ios_client"}},
		{name: "a call, busy", home: app, note: note, status: front.Status{"activity": "in_meeting"},
			answer: `<call to="telegram_call" re="n1">Done.</call>`, want: []string{"send ios_client"}},
		{name: "a question", home: app, note: question, answer: `<send to="telegram_chat" re="n1">Delete it?</send>`,
			want: []string{"send ios_client"}},
		{name: "a question asked by voice", home: voice, note: question, answer: `<send to="telegram_chat" re="n1">Delete it?</send>`,
			want: []string{"send ios_client_voice"}},
		{name: "a question to the app", home: app, note: question, answer: `<send to="ios_client" re="n1">Delete it?</send>`,
			want: []string{"send ios_client"}},
		{name: "a question in a call", home: app, note: urgent, answer: `<call to="telegram_call" re="n1">Delete it?</call>`,
			want: []string{"send ios_client"}},
		{name: "still open", home: app, note: open, answer: `<send to="telegram_chat" re="n1">Still open.</send>`, want: []string{"send ios_client"}},
		{name: "still open, in a call", home: app, note: open, answer: `<call to="telegram_call" re="n1">Still open.</call>`, want: []string{"send ios_client"}},
		{name: "files", home: app, note: filed, answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send ios_client files"}},
		{name: "files the answer left", home: voice, note: filed, answer: `<send to="telegram_chat" re="n1">Done.</send>`,
			want: []string{"send ios_client_voice", "send ios_client files"}},
		{name: "waiting", home: app, note: waiting, answer: `<send to="telegram_chat" re="n1">It waits.</send>`, want: []string{"send ios_client"}},
		{name: "waiting, in a call", home: app, note: waiting, answer: `<call to="telegram_call" re="n1">It waits.</call>`, want: []string{"send ios_client"}},
		{name: "waiting, without a home", note: waiting, answer: `<call to="telegram_call" re="n1">It waits.</call>`, want: []string{"send telegram_chat"}},
		{name: "no home", note: note, answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send telegram_chat"}},
		{name: "a question without a home", note: question, answer: `<send to="telegram_chat" re="n1">Delete it?</send>`, want: []string{"send telegram_chat"}},
		{name: "a home that can't be read", home: app, err: errors.New("the disk is gone"), note: note,
			answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send telegram_chat"}},
		{name: "the app removed", home: app, without: true, note: note, answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send telegram_chat"}},
		{name: "a source of the app that is gone", home: "ios_client_old", note: note, answer: `<send to="telegram_chat" re="n1">Done.</send>`, want: []string{"send ios_client"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := setup.Default()
			d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera"}}
			if tc.without {
				d.Catalog.Sources = slices.DeleteFunc(d.Catalog.Sources, func(s front.Source) bool { return s.Channel == front.ChannelApp })
			}
			c, p, o, err := d.For("me")
			if err != nil {
				t.Fatal(err)
			}
			s := &script{answers: []string{tc.answer, tc.answer, tc.answer}}
			sink := &batches{}
			f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: sink,
				Home: func(_ context.Context, job string) (string, error) {
					if job != "job-1" {
						t.Errorf("the home of %q", job)
					}
					if tc.err != nil {
						return "", tc.err
					}
					return tc.home, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{tc.note}, Status: tc.status})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for i, d := range out.Deliveries {
				s := d.Kind + " " + d.Target
				if d.Home != "" {
					s += " home=" + d.Home
				}
				if len(d.Files) > 0 {
					s += " files"
				}
				got = append(got, s)
				if d.N != i+1 {
					t.Errorf("delivery %d has the number %d", i+1, d.N)
				}
				if home := tc.home != "" && tc.err == nil && !tc.without; home != (d.Job == "job-1") {
					t.Errorf("job %q", d.Job)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("delivered %q, want %q (problems %q)", got, tc.want, out.Problems)
			}
		})
	}
}

// A note passed on as it is needs no model, and a new job for a note carries
// the job it comes from.
func TestPlainNoteAndItsTask(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{answers: []string{`<none re="n1" why="test"/><task re="n1">Look again.</task>`}}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start,
		Home: func(context.Context, string) (string, error) { return front.SourceApp, nil }})
	if err != nil {
		t.Fatal(err)
	}
	note := front.Note{ID: "note-1", Thread: "job-1", Kind: front.NoteTell, Text: "Done.", At: at}
	out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{note}, Plain: true})
	if err != nil || len(s.answers) != 1 || len(out.Deliveries) != 1 || out.Deliveries[0].Target != front.SourceApp || out.Deliveries[0].Text != "Done." {
		t.Fatalf("%+v, %v", out.Deliveries, err)
	}
	note.ID = "note-2"
	out, err = f.Handle(t.Context(), front.Input{Notes: []front.Note{note}})
	if err != nil || len(out.Tasks) != 1 || !out.Tasks[0].New || out.Tasks[0].Job != "job-1" || out.Tasks[0].Source != "" {
		t.Errorf("%+v, %v", out.Tasks, err)
	}
}

// batches is a sink that takes an answer's items together.
type batches struct {
	trace.Mem
	got [][]trace.Item
	err error
}

func (b *batches) EmitAll(items []trace.Item) func(context.Context) error {
	b.got = append(b.got, items)
	return func(context.Context) error { return b.err }
}

// TestAnswerInOneBatch: the blocks of an answer and the changes to them are
// written together, each delivery with its number; a kept message's answer
// waits for that.
func TestAnswerInOneBatch(t *testing.T) {
	t.Parallel()
	f0, s, _ := newFront(t, front.Declared)
	_ = f0
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	sink := &batches{err: errors.New("the disk is full")}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	answer := func(m string) string {
		return `<reply to="telegram_chat" re="` + m + `">One.</reply><task re="` + m + `">Do it.</task><send to="ios_client" re="` + m + `">Two.</send>`
	}
	s.answers = []string{answer("m1"), answer("m2")}
	kept := msg("app-1", front.SourceApp, "do it")
	kept.Kept = true
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{kept}})
	if !errors.Is(err, front.ErrNotStored) || len(out.Deliveries) != 2 || len(out.Tasks) != 1 || out.Stored == nil {
		t.Fatalf("%+v, %v", out, err)
	}
	if len(sink.got) != 1 {
		t.Fatalf("%d batches", len(sink.got))
	}
	var types []string
	var numbers []any
	for _, it := range sink.got[0] {
		types = append(types, it.Type)
		if n := it.Data.(map[string]any)["n"]; n != nil {
			numbers = append(numbers, n)
		}
	}
	if !slices.Equal(types, []string{"runtime.guard", "front.block", "front.block", "front.block"}) || !slices.Equal(numbers, []any{1, 2}) {
		t.Errorf("batch %v, numbers %v", types, numbers)
	}
	// Any other channel's message is answered as before.
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("w-1", "web_chat", "do it")}}); err != nil {
		t.Errorf("a web chat message: %v", err)
	}
}

// A reply to something that is no note shows how that began.
func TestReplyQuoted(t *testing.T) {
	t.Parallel()
	now := at
	f, s := replyFront(t, nil, &now, `<reply to="ios_client" re="m1">Yes.</reply>`)
	m := msg("app-2", front.SourceApp, "sure?")
	m.ReplyTo, m.Quoted = "app-1", "It's \"done\"\nby now."
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{m}}); err != nil {
		t.Fatal(err)
	}
	contains(t, s.last(), ` reply="unknown" reply_text="It's 'done' by now.">sure?<`)
}

// TestSpoken: a delivery says whether its target is heard, by the catalog and
// not by the source's name, and so does its item for a restart.
func TestSpoken(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera"}}
	for i, s := range d.Catalog.Sources {
		if s.ID == front.SourceAppVoice {
			s.ID = "ios_speech"
			d.Catalog.Sources = append(d.Catalog.Sources[:i:i], append([]front.Source{s}, d.Catalog.Sources[i:]...)...)
			break
		}
	}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	_, s, _ := newFront(t, front.Declared)
	sink := &batches{}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	s.answers = []string{`<reply to="ios_client" re="m1">One.</reply><send to="ios_speech" re="m1">Two.</send>`}
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("app-1", front.SourceApp, "say it")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 2 || out.Deliveries[0].Spoken || !out.Deliveries[1].Spoken || out.Deliveries[1].Target != "ios_speech" {
		t.Errorf("deliveries %+v", out.Deliveries)
	}
	var spoken []any
	for _, it := range sink.got[0] {
		spoken = append(spoken, it.Data.(map[string]any)["spoken"])
	}
	if !slices.Equal(spoken, []any{nil, true}) {
		t.Errorf("items: spoken %v", spoken)
	}
}
