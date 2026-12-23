package front_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// script is a fake session: it answers each turn with the next answer and
// records what it was sent.
type script struct {
	mu      sync.Mutex
	answers []string
	sent    []string
	starts  int
	fail    int  // turns that fail before the next answers
	compact bool // the next answer reports a compaction
}

func (s *script) start(context.Context, string, string) (front.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starts++
	return s, nil
}

func (s *script) Turn(_ context.Context, text string) (front.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, text)
	if s.fail > 0 {
		s.fail--
		return front.Answer{}, errors.New("process died")
	}
	if len(s.answers) == 0 {
		return front.Answer{}, errors.New("script: no answer left")
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	compact := s.compact
	s.compact = false
	return front.Answer{Raw: a, SessionID: "sess-1", Model: "claude-test", Thinking: []string{"hmm"}, Compacted: compact}, nil
}

func (s *script) Close() error { return nil }

func (s *script) last() string { return s.sent[len(s.sent)-1] }

var at = time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)

func newFront(t *testing.T, routing string, answers ...string) (*front.Front, *script, *trace.Mem) {
	t.Helper()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	d.Catalog.Settings.Routing = routing
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{answers: answers}
	mem := &trace.Mem{}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: mem, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	return f, s, mem
}

func msg(id, source, text string) front.Msg {
	return front.Msg{ID: id, Source: source, Text: text, At: at}
}

func TestTurn(t *testing.T) {
	t.Parallel()
	f, s, mem := newFront(t, front.Declared,
		`<reply to="telegram_voice" re="m1">Sent it to your Telegram chat.</reply>
<send to="telegram_chat" re="m1">https://example.com/plan</send>
<send to="desktop_text" re="n1">The backup finished.</send>`)
	out, err := f.Handle(t.Context(), front.Input{
		Status: front.Status{"place": "home", "activity": "at_desk"},
		Msgs:   []front.Msg{msg("tg-77", "telegram_voice", "send me the plan link")},
		Notes:  []front.Note{{ID: "note-9", Thread: "job-1", Kind: front.NoteTell, Text: "Nightly backup finished.", At: at}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := s.last()
	for _, want := range []string{`<operator place="home" activity="at_desk"/>`, `<msg id="m1" source="telegram_voice" at="09:30:00">send me the plan link</msg>`,
		`<note id="n1" from="brain" thread="t1" kind="tell" urgency="normal" at="09:30:00">Nightly backup finished.</note>`} {
		if !strings.Contains(env, want) {
			t.Errorf("envelope misses %s:\n%s", want, env)
		}
	}
	if len(out.Problems) != 0 || len(out.Deliveries) != 3 {
		t.Fatalf("output %+v", out)
	}
	if d := out.Deliveries[0]; d.Re != "tg-77" || d.Kind != front.KindReply || d.Target != "telegram_voice" || d.Note {
		t.Errorf("reply %+v", d)
	}
	if d := out.Deliveries[2]; d.Re != "note-9" || !d.Note || d.Target != "desktop_text" {
		t.Errorf("note send %+v", d)
	}
	want := []string{"operator.status", "front.session", "operator.message", "brain.note", "front.turn", "front.thinking", "front.output",
		"front.block", "front.block", "front.block"}
	if got := mem.Types(); !slices.Equal(got, want) {
		t.Errorf("items %v, want %v", got, want)
	}
	for _, it := range mem.Items() {
		if it.Trace != "me" || it.ID == "" {
			t.Errorf("item %s: trace %q id %q", it.Type, it.Trace, it.ID)
		}
		if it.Type == "front.output" && (it.Actor.Session != "sess-1" || it.Actor.Model != "claude-test") {
			t.Errorf("output actor %+v", it.Actor)
		}
	}

	// The status is sent again only when it changes.
	s.answers = []string{`<none re="m2" why="thanks"/>`}
	if _, err := f.Handle(t.Context(), front.Input{Status: front.Status{"place": "home", "activity": "at_desk"},
		Msgs: []front.Msg{msg("tg-78", "telegram_chat", "thanks")}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.last(), "<operator") || !strings.Contains(s.last(), `<msg id="m2"`) {
		t.Errorf("second envelope:\n%s", s.last())
	}
	if s.starts != 1 {
		t.Errorf("%d sessions started, want 1", s.starts)
	}
}

func TestRetry(t *testing.T) {
	t.Parallel()
	f, s, mem := newFront(t, front.Declared,
		`Sure, I'll remind you at five.`,
		`<reply to="web_chat" re="m1">Sure, I'll remind you at five.</reply><task re="m1" ability="reminders">remind Sam at 17:00 to call the dentist</task>`)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("w1", "web_chat", "remind me at five to call the dentist")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.sent) != 2 || !strings.HasPrefix(s.sent[1], "<retry>") || !strings.Contains(s.sent[1], "text outside any block") {
		t.Fatalf("retry not sent: %q", s.sent)
	}
	if len(out.Problems) != 0 || len(out.Deliveries) != 1 || len(out.Tasks) != 1 {
		t.Fatalf("output %+v", out)
	}
	if !slices.Contains(mem.Types(), "front.rejected") {
		t.Error("no front.rejected item")
	}
	for _, it := range mem.Items() {
		if d, _ := it.Data.(map[string]any); it.Type == "front.block" && d["kind"] == front.KindTask && d["source"] != "web_chat" {
			t.Errorf("the task's item doesn't say where it was said: %v", d)
		}
	}
}

func TestStillMalformed(t *testing.T) {
	t.Parallel()
	f, _, mem := newFront(t, front.Declared,
		`<reply to="web_chat" re="m1">Hi.</reply> and more`,
		`<reply to="web_chat" re="m1">Hi.</reply><reply to="fax" re="m2">Yes.</reply>`)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi"), msg("b", "web_chat", "ok?")}})
	if err != nil {
		t.Fatal(err)
	}
	// The valid reply, and the fallback for the message still unanswered.
	if len(out.Deliveries) != 2 || out.Deliveries[0].Re != "a" || out.Deliveries[1].Re != "b" || out.Deliveries[1].Text != front.FallbackReply {
		t.Errorf("deliveries %+v: want the valid reply and a fallback", out.Deliveries)
	}
	if len(out.Problems) != 2 || !strings.Contains(out.Problems[0], `unknown source "fax"`) || !strings.Contains(out.Problems[1], "message m2") {
		t.Errorf("problems %q", out.Problems)
	}
	if n := strings.Count(strings.Join(mem.Types(), " "), "front.problem"); n != 2 {
		t.Errorf("%d front.problem items, want 2", n)
	}
}

// TestRescue: a note still unanswered after the retries gets advice from
// the advisor, given the Front's rules, the envelope and every refused
// answer, and one more try with it.
func TestRescue(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{answers: []string{
		`<reply to="telegram_chat" re="m5">The inbox item is there.</reply>`,
		`<reply to="telegram_chat" re="m5">The inbox item is there.</reply>`,
		`<send to="telegram_chat" re="n1">It's in the go-x inbox now.</send>`,
	}}
	var given string
	mem := &trace.Mem{}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: mem, Now: func() time.Time { return at },
		Advise: func(_ context.Context, prompt, text string) (string, float64, error) {
			given = text
			return `Answer note n1 with <send to="telegram_chat" re="n1">: there is no m5.`, 0.1, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "p1", Thread: "j", Kind: front.NoteTell, Text: "The item is in the inbox.", At: at}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Text != "It's in the go-x inbox now." || len(out.Problems) != 0 {
		t.Errorf("deliveries %+v, problems %q", out.Deliveries, out.Problems)
	}
	for _, want := range []string{"<front_rules>", "<given>", `<answer n="2">`, "no message or note in this turn has that id"} {
		if !strings.Contains(given, want) {
			t.Errorf("the advisor was not given %q", want)
		}
	}
	if !strings.Contains(s.sent[len(s.sent)-1], "<advice>Answer note n1") {
		t.Errorf("the last try had no advice:\n%s", s.sent[len(s.sent)-1])
	}
	if !strings.Contains(strings.Join(mem.Types(), " "), "front.advice") {
		t.Error("no front.advice item")
	}
}

// TestFallback: with no advice, or advice that doesn't help, a note still
// unanswered is passed on as it is; a failed session does the same.
func TestFallback(t *testing.T) {
	t.Parallel()
	f, _, mem := newFront(t, front.Implied,
		`<reply re="m9">Done.</reply>`,
		`<reply re="m9">Done.</reply>`)
	out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "p1", Thread: "j", Kind: front.NoteTell, Text: "The task is created.", Content: "go-x: clean up", At: at}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Text != "The task is created.\n\ngo-x: clean up" || !out.Deliveries[0].Note {
		t.Errorf("deliveries %+v", out.Deliveries)
	}
	if !strings.Contains(strings.Join(mem.Types(), " "), "front.fallback") {
		t.Error("no front.fallback item")
	}

	f, s, _ := newFront(t, front.Implied)
	s.fail = 2
	out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_chat", "hello?")}})
	if err == nil {
		t.Fatal("a session that fails twice is an error")
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Text != "I didn't do that: something went wrong. Please ask me again." || out.Deliveries[0].Target != "telegram_chat" {
		t.Errorf("deliveries %+v", out.Deliveries)
	}
}

// TestReminderFallback: the envelope of a note that says that a question is
// still open asks to name it; the operator doesn't read that when the note's
// text is passed on as it is.
func TestReminderFallback(t *testing.T) {
	t.Parallel()
	f, s, _ := newFront(t, front.Implied)
	s.fail = 99
	n := front.Note{ID: "n-1", Thread: "J1", Kind: front.NoteTell, At: at, Reminds: "q-1", Text: "This question is still open: May it deploy?"}
	out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{n}})
	if err == nil {
		t.Fatal("a session that fails is an error")
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Text != n.Text {
		t.Errorf("deliveries %+v", out.Deliveries)
	}
	if env := s.last(); !strings.Contains(env, "May it deploy?\n(Whoever passes this on must name what the question is about") {
		t.Errorf("envelope:\n%s", env)
	}
}

// TestReminderInstructionCopied: words copied from what the envelope asks of
// whoever passes a reminder on are sent back, as words of the note are.
func TestReminderInstructionCopied(t *testing.T) {
	t.Parallel()
	f, _, _ := newFront(t, front.Declared,
		`<send to="web_chat" re="n1">May it deploy is still open. Whoever passes this on must name what the question is about.</send>`,
		`<send to="web_chat" re="n1">May it deploy? Still waiting on you.</send>`)
	n := front.Note{ID: "n-1", Thread: "J1", Kind: front.NoteTell, At: at, Reminds: "q-1", Text: "This question is still open: May it deploy?"}
	out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{n}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Text != "May it deploy? Still waiting on you." {
		t.Errorf("deliveries %+v", out.Deliveries)
	}
}

// TestRefusedTask: an "On it." whose task stays refused is not said. The
// advisor gets a try, and then the message hears that the assistant got stuck.
func TestRefusedTask(t *testing.T) {
	t.Parallel()
	const stuck = "Sorry, I got stuck on that one. Could you say it again?"
	reply := func(re string) string { return `<reply re="` + re + `">On it.</reply>` }
	task := func(attrs string) string { return `<task` + attrs + `>water the plants</task>` }
	refused := reply("m1") + task(` re="m1" thread="t9"`)
	accepted := reply("m1") + task(` re="m1"`)
	for _, c := range []struct {
		name       string
		answers    []string // the first, the retry and the advised one
		msgs       int
		deliveries []string
		tasks      []string
	}{
		{"refused twice", []string{refused, refused}, 1, []string{"c1 " + stuck}, nil},
		{"refused after advice too", []string{refused, refused, refused}, 1, []string{"c1 " + stuck}, nil},
		{"accepted after advice", []string{refused, refused, accepted}, 1, []string{"c1 On it."}, []string{"c1"}},
		{"unknown re", []string{reply("m1") + task(` re="m9"`), reply("m1") + task(` re="m9"`), reply("m1") + task(` re="m9"`)},
			1, []string{"c1 " + stuck}, nil},
		{"no re", []string{reply("m1") + task(""), reply("m1") + task(""), reply("m1") + task("")},
			1, []string{"c1 " + stuck}, nil},
		{"one of two messages", slices.Repeat([]string{accepted + reply("m2") + task(` re="m2" thread="t9"`)}, 3),
			2, []string{"c1 On it.", "c2 " + stuck}, []string{"c1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := setup.Default()
			d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
			d.Catalog.Settings.Routing = front.Implied
			cat, p, o, err := d.For("me")
			if err != nil {
				t.Fatal(err)
			}
			s := &script{answers: c.answers}
			advised := 0
			cfg := front.Config{Catalog: cat, Persona: p, Operator: o, Start: s.start, Sink: &trace.Mem{}, Now: func() time.Time { return at }}
			// With two answers there is no advisor.
			if len(c.answers) > 2 {
				cfg.Advise = func(context.Context, string, string) (string, float64, error) {
					advised++
					return "Give the task no thread.", 0, nil
				}
			}
			f, err := front.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			msgs := []front.Msg{msg("c1", "telegram_chat", "water the plants"), msg("c2", "telegram_chat", "and again")}
			out, err := f.Handle(t.Context(), front.Input{Msgs: msgs[:c.msgs]})
			if err != nil {
				t.Fatal(err)
			}
			var deliveries, tasks []string
			for _, d := range out.Deliveries {
				deliveries = append(deliveries, d.Re+" "+d.Text)
			}
			for _, k := range out.Tasks {
				tasks = append(tasks, k.Re)
			}
			if !slices.Equal(deliveries, c.deliveries) || !slices.Equal(tasks, c.tasks) {
				t.Errorf("deliveries %q, tasks %q; want %q, %q", deliveries, tasks, c.deliveries, c.tasks)
			}
			if len(s.sent) != len(c.answers) || advised != len(c.answers)-2 {
				t.Errorf("advised %d times in %d turns; want %d in %d", advised, len(s.sent), len(c.answers)-2, len(c.answers))
			}
		})
	}
}

// TestRefusedTaskFailure: when the session fails after a task was sent back, a
// message with no task left hears that nothing was done, not the "On it." that
// promised it. A message whose task was accepted keeps its answer.
func TestRefusedTaskFailure(t *testing.T) {
	t.Parallel()
	const line = "I didn't do that: something went wrong. Please ask me again."
	reply := func(re string) string { return `<reply re="` + re + `">On it.</reply>` }
	task := func(re, thread string) string { return `<task re="` + re + `"` + thread + `>water the plants</task>` }
	const unknown = ` thread="t9"`
	for _, c := range []struct {
		name, answer string
		deliveries   []string
		tasks        []string
	}{
		{"refused", reply("m1") + task("m1", unknown), []string{"c1 " + line}, nil},
		{"one of two messages", reply("m1") + task("m1", "") + reply("m2") + task("m2", unknown),
			[]string{"c1 On it.", "c2 " + line}, []string{"c1"}},
		{"one of two tasks", reply("m1") + task("m1", "") + task("m1", unknown), []string{"c1 On it."}, []string{"c1"}},
		{"unknown re", reply("m1") + task("m9", ""), []string{"c1 " + line}, nil},
		{"no re", reply("m1") + "<task>water the plants</task>", []string{"c1 " + line}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// The answer is sent back, and the session has nothing more to say.
			f, _, _ := newFront(t, front.Implied, c.answer)
			msgs := []front.Msg{msg("c1", "telegram_chat", "water the plants")}
			if strings.Contains(c.answer, `re="m2"`) {
				msgs = append(msgs, msg("c2", "telegram_chat", "and again"))
			}
			out, err := f.Handle(t.Context(), front.Input{Msgs: msgs})
			if err == nil {
				t.Fatal("a session that fails is an error")
			}
			var deliveries, tasks []string
			for _, d := range out.Deliveries {
				deliveries = append(deliveries, d.Re+" "+d.Text)
			}
			for _, k := range out.Tasks {
				tasks = append(tasks, k.Re)
			}
			if !slices.Equal(deliveries, c.deliveries) || !slices.Equal(tasks, c.tasks) {
				t.Errorf("deliveries %q, tasks %q; want %q, %q", deliveries, tasks, c.deliveries, c.tasks)
			}
		})
	}
}

func TestDoNotDisturb(t *testing.T) {
	t.Parallel()
	f, _, mem := newFront(t, front.Declared,
		`<call via="telegram_call" re="n1">Quick one about the invoice.</call><call via="telegram_call" re="n2">The server is down.</call>`)
	out, err := f.Handle(t.Context(), front.Input{
		Status: front.Status{"activity": "in_meeting"},
		Notes: []front.Note{
			{ID: "x1", Kind: front.NoteCall, Text: "Call about the invoice.", At: at},
			{ID: "x2", Kind: front.NoteCall, Urgency: "high", Text: "Production is down.", At: at},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := out.Deliveries[0]; d.Kind != front.KindSend || d.Target != "telegram_chat" {
		t.Errorf("normal call in a meeting: %+v, want a send to telegram_chat", d)
	}
	if d := out.Deliveries[1]; d.Kind != front.KindCall || d.Target != "telegram_call" {
		t.Errorf("high urgency call: %+v, want the call", d)
	}
	if n := strings.Count(strings.Join(mem.Types(), " "), "runtime.guard"); n != 1 {
		t.Errorf("%d guard items, want 1", n)
	}
}

func TestLiveSource(t *testing.T) {
	t.Parallel()
	f, s, _ := newFront(t, front.Declared,
		`<reply to="telegram_call" re="m1">Hi Sam.</reply>`,
		`<reply to="telegram_call" re="m2">It's at five.</reply>`)
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_call", "hi")}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.last(), `<status source="telegram_call" state="active"/>`) {
		t.Errorf("a message from a call should mark it active:\n%s", s.last())
	}
	// The call ends, then a late answer still targets it.
	if _, err := f.Handle(t.Context(), front.Input{Live: map[string]bool{"telegram_call": false}}); err != nil {
		t.Fatal(err)
	}
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c2", "telegram_chat", "when is it?")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.last(), `<status source="telegram_call" state="ended"/>`) {
		t.Errorf("the ended call should reach the next turn:\n%s", s.last())
	}
	if d := out.Deliveries[0]; d.Target != "telegram_chat" {
		t.Errorf("reply to an ended call went to %s, want telegram_chat", d.Target)
	}
}

// TestGreeted: a call's greeting, played as it connected, reaches the next
// turn on the call's status line, without a turn of its own.
func TestGreeted(t *testing.T) {
	t.Parallel()
	f, s, _ := newFront(t, front.Declared, `<reply to="telegram_call" re="m1">It's at five.</reply>`)
	out, err := f.Handle(t.Context(), front.Input{Live: map[string]bool{"telegram_call": true}})
	if err != nil || len(out.Deliveries) > 0 {
		t.Fatalf("going live: %+v, %v", out, err)
	}
	if _, err := f.Handle(t.Context(), front.Input{Greeted: map[string]string{"telegram_call": `Hey! "What's up?"`}}); err != nil {
		t.Fatal(err)
	}
	if len(s.sent) != 0 {
		t.Fatalf("%d turns before the operator spoke, want none", len(s.sent))
	}
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_call", "when is the dentist?")}}); err != nil {
		t.Fatal(err)
	}
	if want := `<status source="telegram_call" state="active" said="Hey! 'What's up?'"/>`; !strings.Contains(s.last(), want) {
		t.Errorf("the greeting should reach the turn:\n%s", s.last())
	}
	if _, err := f.Handle(t.Context(), front.Input{Greeted: map[string]string{"telegram_chat": "hi"}}); err == nil {
		t.Error("a greeting on a source that isn't live: want an error")
	}
}

// TestHangup: a goodbye on an active call ends it; hangup on a chat
// message is sent back.
func TestHangup(t *testing.T) {
	t.Parallel()
	f, s, _ := newFront(t, front.Declared,
		`<reply to="telegram_call" re="m1" hangup="yes">Bye, drive safe.</reply>`,
		`<none re="m2" why="thanks" hangup="yes"/>`,
		`<none re="m2" why="thanks"/>`)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_call", "okay thanks, bye")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Target != "telegram_call" || !slices.Equal(out.Hangup, []string{"telegram_call"}) {
		t.Fatalf("goodbye: %+v", out)
	}
	out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("t1", "telegram_chat", "thanks")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Hangup) != 0 || !strings.Contains(s.last(), "<retry>") || !strings.Contains(s.last(), "hangup") {
		t.Fatalf("hangup on a chat: %+v\n%s", out, s.last())
	}
}

func TestImplied(t *testing.T) {
	t.Parallel()
	f, _, _ := newFront(t, front.Implied,
		`<reply re="m1">It's on your Telegram.</reply><send re="m1">https://example.com</send><send re="n1">Parcel's here.</send>`)
	out, err := f.Handle(t.Context(), front.Input{
		Status: front.Status{"activity": "driving"},
		Msgs:   []front.Msg{msg("v1", "telegram_voice", "send me the link")},
		Notes:  []front.Note{{ID: "p1", Kind: front.NoteTell, Text: "Parcel delivered.", At: at}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range out.Deliveries {
		got = append(got, d.Kind+">"+d.Target)
	}
	if want := []string{"reply>telegram_voice", "send>telegram_chat", "send>telegram_voice"}; !slices.Equal(got, want) {
		t.Errorf("targets %v, want %v", got, want)
	}
}

// TestAsVoice: as="voice" sends a reply or a note's send as the voice
// source of its channel, and a note's content may be copied.
func TestAsVoice(t *testing.T) {
	t.Parallel()
	menu := "Cepelinai su mėsa ir grietine 7.90, šaltibarščiai su bulvėmis 3.60, vištienos kepsnys su ryžiais 6.90"
	f, s, _ := newFront(t, front.Implied,
		`<reply re="m1" as="voice">Sure, I'll read it to you.</reply><send re="n1" as="voice">Today's lunch: `+menu+`.</send>`)
	out, err := f.Handle(t.Context(), front.Input{
		Msgs:  []front.Msg{msg("c1", "telegram_chat", "send me the lunch menu as a voice message")},
		Notes: []front.Note{{ID: "p1", Kind: front.NoteTell, Text: "Here is today's lunch menu.", Content: menu, At: at}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.last(), "<content>"+menu+"</content>") {
		t.Errorf("envelope misses the content:\n%s", s.last())
	}
	var got []string
	for _, d := range out.Deliveries {
		got = append(got, d.Kind+">"+d.Target)
	}
	if want := []string{"reply>telegram_voice", "send>telegram_voice"}; !slices.Equal(got, want) || len(out.Problems) != 0 {
		t.Errorf("targets %v, want %v; problems %q", got, want, out.Problems)
	}

	f, _, _ = newFront(t, front.Implied, `<reply re="m1" as="video">Sure.</reply>`, `<reply re="m1" as="video">Sure.</reply>`)
	out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_chat", "hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Problems) == 0 || !strings.Contains(strings.Join(out.Problems, ";"), `as is voice or text, not "video"`) {
		t.Errorf("problems %q", out.Problems)
	}
}

// TestTaskAs: a task marked as voice marks its job's notes, whose sends
// must then go to a voice source (declared) or go there by themselves
// (implied).
func TestTaskAs(t *testing.T) {
	t.Parallel()
	f, s, _ := newFront(t, front.Declared,
		`<reply to="telegram_chat" re="m1">On it.</reply><task re="m1" as="voice">find today's lunch menu</task>`,
		`<send to="telegram_chat" re="n1">Today: cepelinai.</send>`,
		`<send to="telegram_voice" re="n1">Today: cepelinai.</send>`)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_chat", "send me the menu as a voice message")}})
	if err != nil {
		t.Fatal(err)
	}
	job := out.Tasks[0].Thread
	if out.Tasks[0].Said != "send me the menu as a voice message" {
		t.Errorf("the task does not carry the operator's words: %+v", out.Tasks[0])
	}
	out, err = f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "p1", Thread: job, Kind: front.NoteTell, Text: "The menu.", Content: "cepelinai", At: at}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.sent[1], `as="voice"`) {
		t.Errorf("the note is not marked:\n%s", s.sent[1])
	}
	if !strings.Contains(s.last(), "asked for this as a voice note") {
		t.Errorf("a text send was not sent back:\n%s", s.last())
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Target != "telegram_voice" {
		t.Errorf("deliveries %+v", out.Deliveries)
	}

	f, _, _ = newFront(t, front.Implied,
		`<reply re="m1">On it.</reply><task re="m1" as="voice">find today's lunch menu</task>`,
		`<send re="n1">Today: cepelinai.</send>`)
	out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_chat", "send me the menu as a voice message")}})
	if err != nil {
		t.Fatal(err)
	}
	out, err = f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "p1", Thread: out.Tasks[0].Thread, Kind: front.NoteTell, Text: "The menu.", At: at}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Target != "telegram_voice" || len(out.Problems) != 0 {
		t.Errorf("deliveries %+v, problems %q", out.Deliveries, out.Problems)
	}
}

// TestTaskWords: a task for the operator's message carries their words, when
// they wrote them and what they replied to; one for a brain's note carries
// none of that.
func TestTaskWords(t *testing.T) {
	t.Parallel()
	f, _, _ := newFront(t, front.Declared,
		`<reply to="web_chat" re="m1">Sure.</reply><task re="m1">water the plants</task>`,
		`<send to="web_chat" re="n1">It asks whether to go on.</send><task re="n1" thread="t1">yes, go on</task>`)
	wrote := at.Add(-time.Minute)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "w1", Source: "web_chat", Text: "water them", At: wrote, ReplyTo: "note-4"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tasks) != 1 || out.Tasks[0].Said != "water them" || !out.Tasks[0].At.Equal(wrote) || out.Tasks[0].ReplyTo != "note-4" {
		t.Fatalf("task %+v, want the words and %v", out.Tasks, wrote)
	}
	out, err = f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "q1", Thread: out.Tasks[0].Thread, Kind: front.NoteAsk, Text: "Go on?", At: at}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tasks) != 1 || out.Tasks[0].Said != "" || !out.Tasks[0].At.IsZero() || out.Tasks[0].ReplyTo != "" {
		t.Fatalf("task %+v, want no words", out.Tasks)
	}
}

func TestThreads(t *testing.T) {
	t.Parallel()
	f, s, _ := newFront(t, front.Declared,
		`<reply to="web_chat" re="m1">Sure, I'll move it.</reply><task re="m1">move the dentist to Friday</task>`,
		`<send to="web_chat" re="n1">Friday at ten or two?</send>`,
		`<reply to="web_chat" re="m2">Okay, ten it is.</reply><task re="m2" thread="t1">ten</task><task re="m2" thread="t9">?</task>`,
		// An unknown thread is sent back once; the same answer again stays a problem.
		`<reply to="web_chat" re="m2">Okay, ten it is.</reply><task re="m2" thread="t1">ten</task><task re="m2" thread="t9">?</task>`,
	)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("w1", "web_chat", "move the dentist to Friday")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tasks) != 1 || !out.Tasks[0].New || out.Tasks[0].Thread == "" || out.Tasks[0].Re != "w1" {
		t.Fatalf("task %+v", out.Tasks)
	}
	job := out.Tasks[0].Thread

	// The job asks back; the receipt and the note name the same short thread.
	if _, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "q1", Thread: job, Kind: front.NoteAsk, Text: "10:00 or 14:00?", At: at}}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<started re="m1" thread="t1"/>`, `<note id="n1" from="brain" thread="t1" kind="ask"`} {
		if !strings.Contains(s.last(), want) {
			t.Errorf("envelope misses %s:\n%s", want, s.last())
		}
	}

	out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("w2", "web_chat", "ten")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tasks) != 1 || out.Tasks[0].Thread != job || out.Tasks[0].New {
		t.Errorf("continuation %+v, want thread %s", out.Tasks, job)
	}
	if len(out.Problems) != 1 || !strings.Contains(out.Problems[0], `no thread "t9"`) {
		t.Errorf("problems %q", out.Problems)
	}
}

func TestSessionFailure(t *testing.T) {
	t.Parallel()
	f, s, mem := newFront(t, front.Declared,
		`<reply to="web_chat" re="m1">Hi.</reply>`,
		`<reply to="web_chat" re="m2">Still here.</reply>`,
		`<reply to="web_chat" re="m4">Yes.</reply>`)
	// The process dies: the turn is retried once on a fresh session, with a recap.
	if _, err := f.Handle(t.Context(), front.Input{Status: front.Status{"place": "home"}, Msgs: []front.Msg{msg("a", "web_chat", "hi")}}); err != nil {
		t.Fatal(err)
	}
	s.fail = 1
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("b", "web_chat", "are you there")}})
	if err != nil {
		t.Fatal(err)
	}
	if s.starts != 2 || len(out.Deliveries) != 1 || out.Deliveries[0].Re != "b" {
		t.Fatalf("retry: %d starts, %+v", s.starts, out.Deliveries)
	}
	for _, want := range []string{"<recap", `<line by="operator" source="web_chat"`, ">hi</line>", `<line by="you" source="web_chat" kind="reply"`, ">Hi.</line>",
		`<operator place="home"/>`, `<msg id="m2" source="web_chat"`} {
		if !strings.Contains(s.last(), want) {
			t.Errorf("the retried turn misses %s:\n%s", want, s.last())
		}
	}
	if !slices.Contains(mem.Types(), "front.restart") || !slices.Contains(mem.Types(), "front.problem") {
		t.Errorf("items: %v", mem.Types())
	}

	// It dies twice: the turn fails, and the next one starts a session, short ids going on.
	s.fail = 2
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c", "web_chat", "hello?")}}); err == nil {
		t.Fatal("want the session error")
	}
	out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("d", "web_chat", "now?")}})
	if err != nil {
		t.Fatal(err)
	}
	if s.starts != 4 || out.Deliveries[0].Re != "d" || !strings.Contains(s.last(), `<msg id="m4"`) || !strings.Contains(s.last(), "<recap") {
		t.Errorf("after two failures: %d starts, envelope:\n%s", s.starts, s.last())
	}
}

func TestCompactionRestart(t *testing.T) {
	t.Parallel()
	f, s, mem := newFront(t, front.Declared,
		`<reply to="web_chat" re="m1">Hi.</reply>`,
		`<reply to="web_chat" re="m2">Fine.</reply>`)
	s.compact = true
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi")}}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(mem.Types(), "front.restart") {
		t.Fatal("a compacted session is not replaced")
	}
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("b", "web_chat", "how are you")}}); err != nil {
		t.Fatal(err)
	}
	if s.starts != 2 || !strings.Contains(s.last(), "<recap") || !strings.Contains(s.last(), `<msg id="m2"`) {
		t.Errorf("after compaction: %d starts, envelope:\n%s", s.starts, s.last())
	}
	// The recap goes once.
	s.answers = append(s.answers, `<reply to="web_chat" re="m3">Ok.</reply>`)
	if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c", "web_chat", "ok")}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.last(), "<recap") {
		t.Errorf("the recap again:\n%s", s.last())
	}
}

func TestInputErrors(t *testing.T) {
	t.Parallel()
	f, _, _ := newFront(t, front.Declared)
	for name, in := range map[string]front.Input{
		"unknown source":   {Msgs: []front.Msg{msg("a", "fax", "hi")}},
		"repeated id":      {Msgs: []front.Msg{msg("a", "web_chat", "hi"), msg("a", "web_chat", "hi")}},
		"bad status value": {Status: front.Status{"place": "moon"}},
		"bad note kind":    {Notes: []front.Note{{ID: "n", Kind: "shout", Text: "x"}}},
		"not live":         {Live: map[string]bool{"web_chat": true}},
	} {
		if _, err := f.Handle(t.Context(), in); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in             string
		blocks, errors int
		stray          bool
	}{
		{`<reply to="web_chat" re="m1">Hi &amp; bye</reply>`, 1, 0, false},
		{`<reply to="desktop_voice" re="m1">Hi<bubble>Hi</bubble></reply><none re="n1" why="hold"/>`, 2, 0, false},
		{`hello <reply to="web_chat" re="m1">Hi</reply>`, 1, 0, true},
		{`<reply to="web_chat">Hi</reply>`, 1, 1, false},
		{`<shout re="m1">Hi</shout>`, 0, 1, false},
		{`<reply to="web_chat" re="m1">Hi`, 1, 1, false},
		{`<send to="web_chat" re="m1">Hi<bubble>x</bubble></send>`, 1, 1, false},
		{`<task re="m1" ability="reminders" to="x">do</task>`, 1, 1, false},
	} {
		p := front.Parse(tc.in)
		if len(p.Blocks) != tc.blocks || len(p.Errors) != tc.errors || (len(p.Stray) > 0) != tc.stray {
			t.Errorf("%s: %d blocks, errors %q, stray %q", tc.in, len(p.Blocks), p.Errors, p.Stray)
		}
	}
	if b := front.Parse(`<reply to="desktop_voice" re="m1">Hello there<bubble>Hello</bubble></reply>`).Blocks[0]; b.Text != "Hello there" || b.Bubble != "Hello" {
		t.Errorf("bubble split: %+v", b)
	}
}

func TestNoteDefaultAndExpiry(t *testing.T) {
	at := time.Date(2026, 12, 14, 10, 10, 0, 0, time.UTC)
	env := envelopeNote(t, front.Note{ID: "j1", Thread: "job1", Kind: front.NoteAsk, Urgency: "normal", Via: "text",
		Text: "Which Tom?", Default: "Tom Baker", Expires: at.Add(30 * time.Minute), At: at})
	want := `<note id="n1" from="brain" thread="t1" kind="ask" urgency="normal" via="text" default="Tom Baker" expires="10:40" at="10:10:00">Which Tom?</note>`
	if !strings.Contains(env, want) {
		t.Fatalf("envelope:\n%s\nwant %s", env, want)
	}
	env = envelopeNote(t, front.Note{ID: "j2", Thread: "job2", Kind: front.NoteAsk, Urgency: "low", Text: "Which day?",
		Expires: at.Add(24 * time.Hour), At: at})
	if !strings.Contains(env, `expires="Tue 10:10"`) {
		t.Fatalf("envelope:\n%s", env)
	}
}

func TestOperatorZone(t *testing.T) {
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", Zone: "Europe/Vilnius"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{answers: []string{`<none re="n1" why="test"/>`}}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	n := front.Note{ID: "j1", Thread: "job1", Kind: front.NoteAsk, Text: "Which Tom?",
		At: time.Date(2026, 12, 14, 22, 10, 0, 0, time.UTC), Expires: time.Date(2026, 12, 14, 22, 40, 0, 0, time.UTC)}
	if _, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{n}}); err != nil {
		t.Fatal(err)
	}
	// 22:10 UTC is past midnight in Vilnius: the expiry is on the note's day.
	if env := s.last(); !strings.Contains(env, `expires="00:40" at="00:10:00"`) {
		t.Fatalf("envelope:\n%s", env)
	}
	o.Zone = "Mars/Olympus"
	if _, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start}); err == nil {
		t.Fatal("unknown zone accepted")
	}
}

// envelopeNote runs one turn with n and returns the envelope the session saw.
func envelopeNote(t *testing.T, n front.Note) string {
	t.Helper()
	f, s, _ := newFront(t, front.Declared, `<none re="n1" why="test"/>`)
	if _, err := f.Handle(t.Context(), front.Input{Status: front.Status{"place": "home"}, Notes: []front.Note{n}}); err != nil {
		t.Fatal(err)
	}
	return s.last()
}

func TestWarmAndRecycle(t *testing.T) {
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{answers: []string{`<reply to="telegram_chat" re="m1">Hi.</reply>`}}
	now := at
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := f.Warm(ctx); err != nil || s.starts != 1 {
		t.Fatalf("warm: %v, %d starts", err, s.starts)
	}
	// The first message uses the warm session.
	if _, err := f.Handle(ctx, front.Input{Msgs: []front.Msg{msg("1", "telegram_chat", "hi")}}); err != nil || s.starts != 1 {
		t.Fatalf("handle: %v, %d starts", err, s.starts)
	}
	now = now.Add(29 * time.Minute)
	if ok, err := f.Recycle(ctx); ok || err != nil {
		t.Errorf("recycled before the idle time: %v %v", ok, err)
	}
	now = now.Add(2 * time.Minute)
	if ok, err := f.Recycle(ctx); !ok || err != nil || s.starts != 2 {
		t.Errorf("not recycled after 31 idle minutes: %v %v, %d starts", ok, err, s.starts)
	}
	if ok, _ := f.Recycle(ctx); ok {
		t.Error("a fresh session was recycled at once")
	}
}

// While no work can be started a task is refused, and the operator is told so
// rather than left with "On it.".
func TestNoWork(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	d.Catalog.Settings.Routing = front.Implied
	cat, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	promise := `<reply re="m1">On it.</reply><task re="m1">water the plants</task>`
	for name, c := range map[string]struct{ second, want string }{
		"says so":  {`<reply re="m1">I can't do that now.</reply>`, "I can't do that now."},
		"keeps on": {promise, "I can't get that done right now. Ask me again later."},
	} {
		s := &script{answers: []string{promise, c.second}}
		f, err := front.New(front.Config{Catalog: cat, Persona: p, Operator: o, Start: s.start, Sink: &trace.Mem{}, NoWork: true})
		if err != nil {
			t.Fatal(err)
		}
		out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("c1", "telegram_chat", "water the plants")}})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Tasks) != 0 || len(out.Deliveries) != 1 || out.Deliveries[0].Text != c.want {
			t.Errorf("%s: tasks %+v, deliveries %+v", name, out.Tasks, out.Deliveries)
		}
		if !strings.Contains(s.last(), "no work can be started") {
			t.Errorf("%s: the retry says %q", name, s.last())
		}
	}
}
