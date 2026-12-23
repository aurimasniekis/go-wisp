package iosapp_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/oggopus"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	tgram "github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

type object = map[string]any

// opened is the app's first snapshot.
func (w *wisp) opened(t *testing.T) {
	t.Helper()
	if _, err := w.app.Snapshot(t.Context(), "me", 1); err != nil {
		t.Fatal(err)
	}
}

// openLog opens the log of a database that nothing runs over.
func openLog(t *testing.T, db *store.DB) {
	t.Helper()
	l, err := applog.Open(t.Context(), db, applog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := l.Snapshot(t.Context(), "me", 1); err != nil {
		t.Fatal(err)
	}
}

// TestFollowerCatchesUp: the app's files learn that an operator's items were
// read through, from when a voice note's 30 days count.
func TestFollowerCatchesUp(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	openLog(t, db)
	w := run(t, db, &model{}, options{})
	waitFor(t, "the items read through", func() bool { return w.files.CaughtUp("me") })
}

// item is an item as the assistants and the gateways write it, made at at.
func item(at time.Time, typ, source, span string, data object) trace.Item {
	return trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Span: span, Source: source,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "test"}, Type: typ, Data: data}
}

func insert(t *testing.T, db *store.DB, items ...trace.Item) {
	t.Helper()
	for _, it := range items {
		if err := trace.Insert(t.Context(), db, it); err != nil {
			t.Fatal(err)
		}
	}
}

func said(at time.Time, source, id, text string) trace.Item {
	return item(at, "operator.message", source, "", object{"id": id, "text": text, "at": at})
}

func block(at time.Time, source, turn, re, text string) trace.Item {
	return item(at, "front.block", source, turn, object{"kind": "reply", "target": source, "re": re, "text": text, "n": 1})
}

// brief is a row in short: who, the channel, the state, what it replies to by
// its text, and the words.
func (w *wisp) brief(t *testing.T) []string {
	t.Helper()
	rows := w.rows(t)
	var out []string
	for _, r := range rows {
		s := string(r.From) + " " + r.Via
		if r.State != "" {
			s += " " + string(r.State)
		}
		if i := slices.IndexFunc(rows, func(o applog.Row) bool { return o.ID == r.ReplyTo }); i >= 0 {
			s += " to " + rows[i].Text
		}
		out = append(out, s+": "+r.Text)
	}
	return out
}

// shows waits until the log has these rows, in any order, and a while for more.
func (w *wisp) shows(t *testing.T, want ...string) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	ok := func() bool { return slices.Equal(slices.Sorted(slices.Values(w.brief(t))), want) }
	for end := time.Now().Add(10 * time.Second); !ok() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	time.Sleep(100 * time.Millisecond) // nothing more may come
	if !ok() {
		t.Fatalf("the log has\n%s\nwant\n%s", strings.Join(w.brief(t), "\n"), strings.Join(want, "\n"))
	}
}

func onTelegram(id, text string) string {
	return fmt.Sprintf(`<reply to="telegram_chat" re=%q>Re: %s</reply>`, id, text)
}

// TestOtherChannels: what is said on Telegram and in the web chat comes to an
// app that has opened its log, from then on, and goes nowhere else.
func TestOtherChannels(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{say: onTelegram}, options{})
	w.on(t, "telegram_chat", "tg-0", "before", "")
	w.items.Flush()
	time.Sleep(100 * time.Millisecond)
	if rows := w.brief(t); len(rows) != 0 {
		t.Fatalf("rows for an app that was never used: %q", rows)
	}
	w.opened(t)
	w.on(t, "telegram_chat", "tg-1", "hello", "")
	w.on(t, "web_chat", "w-1", "and here", "")
	w.on(t, "api", "api-1", "from a script", "")
	w.shows(t,
		"operator telegram done: hello", "assistant telegram to hello: Re: hello",
		"operator web done: and here", "assistant telegram to and here: Re: and here",
		"assistant telegram: Re: from a script")
	if got := w.tg.sent(); !slices.Equal(got, []string{"Re: before", "Re: hello", "Re: and here", "Re: from a script"}) {
		t.Errorf("Telegram got %q", got)
	}
	s, err := w.app.Snapshot(t.Context(), "me", 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Chats[0].Unread != 0 {
		t.Errorf("%d unread", s.Chats[0].Unread)
	}
	if err := w.gw.FollowProblem(); err != nil {
		t.Error(err)
	}
}

// TestFollowedOnce: every item gives its rows once, whatever order they are
// written in, with a stop between any two of them and with each written while
// wisp runs or while it doesn't.
func TestFollowedOnce(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{true, false} {
		t.Run(fmt.Sprintf("running %v", running), func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			openLog(t, db)
			at := time.Now()
			after := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
			items := []trace.Item{
				said(after(1), "telegram_chat", "tg-1", "one"),
				block(after(2), "telegram_chat", "t1", "tg-1", "Uno."),
				item(after(3), "telegram.call", "telegram_call", "", object{"state": "ended", "duration_s": 230}),
				item(after(4), "telegram.call", "telegram_call", "", object{"state": "ended", "reason": "missed", "duration_s": 0}),
				item(after(5), "gateway.untaken", "web_chat", "", object{"id": "w-1", "text": "lost", "at": after(5), "line": "Not now."}),
				item(after(6), "gateway.companion", "telegram_call", "t2", object{"kind": "call", "target": "telegram_chat", "text": "[softly] Wake up.", "n": 1}),
				said(after(7), "web_chat", "w-2", "two"),
			}
			// Later ones first; the answer still after what it answers.
			order := []int{6, 0, 5, 1, 4, 2, 3}
			for _, i := range order {
				var w *wisp
				if running {
					w = run(t, db, &model{}, options{})
					n := len(w.rows(t))
					insert(t, db, items[i])
					waitFor(t, "a row", func() bool { return len(w.rows(t)) > n })
				} else {
					insert(t, db, items[i])
					w = run(t, db, &model{}, options{})
					waitFor(t, "a row", func() bool { return len(w.rows(t)) > 0 })
				}
				w.stop(t)
			}
			w := run(t, db, &model{}, options{})
			w.shows(t, "operator telegram done: one", "assistant telegram to one: Uno.",
				"system telegram: Call on Telegram, 4 min", "system telegram: Call on Telegram, not answered",
				"operator web failed: lost", "system web to lost: Not now.",
				"assistant telegram: Wake up.", "operator web done: two")
		})
	}
}

// TestNotShown: what has no row.
func TestNotShown(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	insert(t, db, said(time.Now().Add(-time.Second), "telegram_chat", "tg-0", "before the app"))
	openLog(t, db)
	change(t, db, `INSERT INTO conversations (id, operator, origin, started_at, last_at, playground) VALUES ('tried', 'me', 'operator', 1, 1, 1)`)
	now := time.Now()
	inConversation := func(it trace.Item, id string) trace.Item { it.Conversation = id; return it }
	marked := func(it trace.Item, key string, v any) trace.Item { it.Data.(object)[key] = v; return it }
	insert(t, db,
		inConversation(said(now, "telegram_chat", "pg-1", "playground"), "tried"),
		inConversation(block(now, "telegram_chat", "t1", "pg-1", "playground"), "tried"),
		said(now, "api", "api-1", "script"),
		said(now, "ios_client", "app-row-1", "the app's own"),
		said(now, "telegram_call", "call-1", "a call's words"),
		block(now, "telegram_call", "t3", "call-1", "a call's words"),
		said(now, "no_such_source", "x-1", "lost source"),
		marked(block(now, "telegram_chat", "t4", "n1", "in the app already"), "copy", true),
		marked(block(now, "telegram_chat", "t5", "tg-1", "held back"), "kind", "none"),
		marked(block(now, "telegram_chat", "t6", "tg-1", "a job"), "kind", "task"),
		item(now, "runtime.guard", "telegram_chat", "t7", object{"why": "no number"}),
		item(now, "gateway.companion", "telegram_call", "t8", object{"kind": "call", "target": "ios_client", "text": "at home", "n": 1}),
		item(now, "gateway.companion", "telegram_call", "t9", object{"kind": "call", "target": "telegram_chat", "text": "marked", "n": 1, "copy": true}),
		item(now, "operator.message", "telegram_chat", "", object{"id": 7}), // can't be read
		said(now, "telegram_chat", "tg-9", "shown"))
	w := run(t, db, &model{}, options{})
	w.shows(t, "operator telegram done: shown")
}

// TestConversationNotStored: an item waits for its conversation, which says
// whether it is the playground's. One that never comes holds nothing up for
// long.
func TestConversationNotStored(t *testing.T) {
	t.Parallel()
	in := func(it trace.Item, id string) trace.Item { it.Conversation = id; return it }
	t.Run("late", func(t *testing.T) {
		t.Parallel()
		db := seeded(t)
		openLog(t, db)
		w := run(t, db, &model{}, options{convWait: time.Hour})
		now := time.Now()
		insert(t, db, said(now, "telegram_chat", "tg-1", "first"), in(said(now.Add(1), "telegram_chat", "tg-2", "second"), "c1"),
			said(now.Add(2), "telegram_chat", "tg-3", "third"))
		w.shows(t, "operator telegram done: first")
		change(t, db, `INSERT INTO conversations (id, operator, origin, started_at, last_at) VALUES ('c1', 'me', 'operator', 1, 1)`)
		w.shows(t, "operator telegram done: first", "operator telegram done: second", "operator telegram done: third")
	})
	t.Run("never", func(t *testing.T) {
		t.Parallel()
		db := seeded(t)
		openLog(t, db)
		w := run(t, db, &model{}, options{convWait: 50 * time.Millisecond})
		now := time.Now()
		insert(t, db, in(said(now, "telegram_chat", "tg-1", "live"), "c1"), in(block(now.Add(1), "telegram_chat", "t1", "tg-1", "Answer."), "c1"),
			in(said(now.Add(2), "telegram_chat", "pg-1", "tried"), "c2"), in(block(now.Add(3), "telegram_chat", "t2", "pg-1", "Tried."), "c2"))
		w.shows(t, "operator telegram done: live", "assistant telegram to live: Answer.")
	})
}

// TestBrokenLog: while the log can't be written, Telegram works as ever, and
// the rows come once it can.
func TestBrokenLog(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{say: onTelegram}, options{})
	w.opened(t)
	change(t, db, "CREATE TRIGGER refuse BEFORE INSERT ON app_messages BEGIN SELECT RAISE(ABORT, 'the disk is full'); END")
	for i := range 3 {
		w.on(t, "telegram_chat", fmt.Sprintf("tg-%d", i), fmt.Sprintf("word %d", i), "")
	}
	waitFor(t, "the answers on Telegram", func() bool { return len(w.tg.sent()) == 3 })
	waitFor(t, "a problem", func() bool { return w.gw.FollowProblem() != nil })
	if rows := w.rows(t); len(rows) != 0 {
		t.Fatalf("%d rows", len(rows))
	}
	change(t, db, "DROP TRIGGER refuse")
	var want []string
	for i := range 3 {
		want = append(want, fmt.Sprintf("operator telegram done: word %d", i), fmt.Sprintf("assistant telegram to word %[1]d: Re: word %[1]d", i))
	}
	w.shows(t, want...)
	waitFor(t, "an end of the problem", func() bool { return w.gw.FollowProblem() == nil })
	if got := w.tg.sent(); len(got) != 3 {
		t.Errorf("Telegram got %q", got)
	}
}

// TestLateItems: items that the database refused at first and that were kept in
// memory are written long after later ones, and still give their rows.
func TestLateItems(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{}, options{})
	w.opened(t)
	// The log was opened long ago.
	change(t, db, "UPDATE app_operators SET follow_from = ?", trace.NewID(time.Now().Add(-48*time.Hour)))
	old := time.Now().Add(-5 * time.Hour)
	stored := trace.EmitAll(w.gw.Items(w.items), []trace.Item{said(old, "telegram_chat", "tg-1", "late")})
	insert(t, db, said(time.Now(), "telegram_chat", "tg-2", "in time"))
	waitFor(t, "the later one", func() bool { return slices.Contains(w.brief(t), "operator telegram done: in time") })
	time.Sleep(100 * time.Millisecond) // it reads only a little back by now
	if err := stored(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.shows(t, "operator telegram done: in time", "operator telegram done: late")
}

// TestFollowerAndRetention: what the pruning of conversations took from the log
// doesn't come back, and what the follower never read isn't lost by its age.
func TestFollowerAndRetention(t *testing.T) {
	t.Parallel()
	for read, want := range map[bool][]string{true: {"operator telegram done: new"}, false: {"operator telegram done: new", "operator telegram done: old"}} {
		db := seeded(t)
		d, err := setup.Load(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		d.Conversations.Keep = time.Hour
		if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
			t.Fatal(err)
		}
		openLog(t, db)
		now := time.Now()
		position := now.Add(-4 * time.Hour)
		if read {
			position = now.Add(-time.Minute)
		}
		change(t, db, "UPDATE app_operators SET follow_from = ?, followed = ?", trace.NewID(now.Add(-24*time.Hour)), trace.NewID(position))
		insert(t, db, said(now.Add(-3*time.Hour), "telegram_chat", "tg-1", "old"), said(now, "telegram_chat", "tg-2", "new"))
		w := run(t, db, &model{}, options{})
		w.shows(t, want...)
		w.stop(t)
	}
}

// TestClockAhead: an item from a clock that was ahead doesn't hide those made
// once it is set right.
func TestClockAhead(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	openLog(t, db)
	insert(t, db, said(time.Now().Add(30*24*time.Hour), "telegram_chat", "tg-1", "ahead"))
	w := run(t, db, &model{}, options{})
	w.shows(t, "operator telegram done: ahead")
	for i := range 2 {
		insert(t, db, said(time.Now(), "telegram_chat", fmt.Sprintf("tg-%d", i+2), fmt.Sprintf("right %d", i)))
		waitFor(t, "the row", func() bool { return len(w.rows(t)) == i+2 })
		w.stop(t)
		w = run(t, db, &model{}, options{})
	}
	w.shows(t, "operator telegram done: ahead", "operator telegram done: right 0", "operator telegram done: right 1")
}

// TestTakenLater: a message that no assistant took, given again after a restart,
// changes its row. It never goes back.
func TestTakenLater(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	openLog(t, db)
	w := run(t, db, &model{}, options{})
	at := time.Now()
	untaken := func() trace.Item {
		return item(time.Now(), "gateway.untaken", "telegram_chat", "", object{"id": "tg-1", "text": "hello", "at": at, "line": "Not now."})
	}
	insert(t, db, untaken())
	w.shows(t, "operator telegram failed: hello", "system telegram to hello: Not now.")
	again := said(at, "telegram_chat", "tg-1", "hello")
	insert(t, db, again)
	w.shows(t, "operator telegram done: hello", "system telegram to hello: Not now.")
	insert(t, db, untaken(), said(at.Add(20*time.Second), "telegram_chat", "tg-1", "hello"))
	w.shows(t, "operator telegram done: hello", "system telegram to hello: Not now.")
}

// voiceNote is a voice note kept for the app.
func (w *wisp) voiceNote(t *testing.T, message string) *front.File {
	t.Helper()
	ogg, err := oggopus.Encode(tone(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return w.gw.KeepVoice(t.Context(), "me", tgram.VoiceNote{OGG: ogg, Seconds: 1, Message: message,
		Waveform: base64.StdEncoding.EncodeToString(make([]byte, 63))})
}

// TestTelegramVoice: voice notes both ways are voice rows with their audio. The
// answer's words are there before it, and one without words gets them when it is
// heard on a later try.
func TestTelegramVoice(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{}, options{})
	if f := w.voiceNote(t, "tg-0"); f != nil {
		t.Fatalf("kept for an app that was never used: %+v", f)
	}
	w.opened(t)
	in, out := w.voiceNote(t, "tg-1"), w.voiceNote(t, "")
	if in == nil || out == nil || in.Kind != appfiles.KindVoice || in.Duration != 1 || in.Waveform == "" {
		t.Fatalf("kept %+v and %+v", in, out)
	}
	at := time.Now()
	insert(t, db, item(at, "telegram.unheard", "telegram_voice", "", object{"id": "tg-1", "at": at, "reason": "unavailable",
		"line": "I can't hear.", "files": []front.File{*in}}),
		item(at, "telegram.unheard", "telegram_voice", "", object{"id": "tg-2", "at": at, "reason": "unreadable", "line": "Broken."}))
	w.shows(t, "operator telegram failed: ", "system telegram to : I can't hear.", "operator telegram failed: ", "system telegram to : Broken.")
	row := w.rows(t)[0]
	if a := row.Attachment; row.Transcript != applog.TranscriptFailed || row.TranscriptReason != "unavailable" || a == nil || a.ID != in.ID ||
		a.Kind != appfiles.KindVoice || a.Waveform != in.Waveform || a.Duration.Int64 != 1 {
		t.Errorf("the voice note: %+v %+v", row, a)
	}

	heard := said(at, "telegram_voice", "tg-1", "buy milk")
	heard.Data.(object)["said"], heard.Data.(object)["files"] = "buy milk", []front.File{*in}
	voiced := item(time.Now().Add(time.Millisecond), "telegram.message", "telegram_voice", "t1", object{"direction": "out", "kind": "voice", "n": 1,
		"attachment": out.ID, "size": out.Size, "duration_s": 1, "waveform": out.Waveform})
	insert(t, db, heard, voiced) // before its block
	waitFor(t, "the words", func() bool { return w.rows(t)[0].Transcript == applog.TranscriptDone })
	insert(t, db, block(time.Now(), "telegram_voice", "t1", "tg-1", "Noted."))
	waitFor(t, "the answer's audio", func() bool { rows := w.rows(t); return rows[len(rows)-1].File == out.ID })
	rows := w.rows(t)
	if r := rows[0]; r.Text != "buy milk" || r.State != applog.StateDone || r.File != in.ID {
		t.Errorf("once heard: %+v", r)
	}
	if r := rows[len(rows)-1]; r.Text != "Noted." || r.ReplyTo != rows[0].ID || r.Attachment.Kind != appfiles.KindVoice {
		t.Errorf("the answer: %+v", r)
	}
	if len(rows) != 5 {
		t.Errorf("%d rows", len(rows))
	}
}

// TestFilesFromElsewhere: a message's files are a group, its words without the
// lines that name them.
func TestFilesFromElsewhere(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{}, options{})
	w.opened(t)
	a, b := w.made(t, "a.png", picture(t, 30)), w.made(t, "b.txt", []byte("notes"))
	at := time.Now()
	insert(t, db, item(at, "operator.message", "web_chat", "", object{"id": "w-1", "at": at, "text": "look\n[photo a.png]\n[document b.txt]",
		"said": "look", "files": []front.File{front.FileOf(a), front.FileOf(b)}}))
	w.shows(t, "operator web done: look", "operator web done: ")
	rows := w.rows(t)
	if rows[0].File != a.ID || rows[1].File != b.ID || rows[0].Group.Key == "" || rows[0].Group.Key != rows[1].Group.Key || rows[1].Group.Size != 2 {
		t.Errorf("rows %+v", rows)
	}
}

// noCalls is Telegram that can't call.
type noCalls struct{ telegram }

func (g *noCalls) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	if d.Target == "telegram_call" {
		return errors.New("the line is busy")
	}
	return g.telegram.Deliver(ctx, op, d, turn)
}

// TestCallInWriting: a call that can't be made has its words in the chat, and in
// the app once.
func TestCallInWriting(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{say: func(id, _ string) string {
		return fmt.Sprintf(`<reply to="telegram_chat" re=%[1]q>Calling.</reply><call via="telegram_call" re=%[1]q>The backup failed.</call>`, id)
	}}, options{held: true})
	w.opened(t)
	tg := &noCalls{}
	w.startWith(t, tg)
	w.on(t, "telegram_chat", "tg-1", "call me", "")
	w.shows(t, "operator telegram done: call me", "assistant telegram to call me: Calling.", "assistant telegram to call me: The backup failed.")
	if got := tg.sent(); !slices.Equal(got, []string{"Calling.", "The backup failed."}) {
		t.Errorf("Telegram got %q", got)
	}
}

// TestAnsweringARowFromTelegram: a question that the app has only as a row from
// Telegram. A reply to the row answers it, a plain yes doesn't.
func TestAnsweringARowFromTelegram(t *testing.T) {
	t.Parallel()
	for _, reply := range []bool{false, true} {
		t.Run(fmt.Sprintf("a reply %v", reply), func(t *testing.T) {
			t.Parallel()
			f := &workers{}
			w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f})
			w.opened(t)
			w.on(t, "telegram_chat", "tg-1", "new deploy", "")
			waitFor(t, "a start", func() bool { return slices.Contains(w.told(t), "Started.") })
			w.asked(t, f, "p1", func() []string { return w.told(t) }, w.tg.sent)
			rows := w.rows(t)
			i := slices.IndexFunc(rows, func(r applog.Row) bool { return r.Text == "May it do p1?" })
			if rows[i].Via != "telegram" {
				t.Fatalf("the question: %+v", rows[i])
			}
			if reply {
				w.send(t, 1, "yes", rows[i].ID)
				decided(t, f, "p1 true")
				return
			}
			w.send(t, 1, "yes", 0)
			undecided(t, f)
		})
	}
}

// TestVoiceNoteNotKept: a voice note that can't be kept is no error: its message
// goes on without.
func TestVoiceNoteNotKept(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{}, options{})
	w.opened(t)
	change(t, db, "DELETE FROM app_operators")
	if f := w.voiceNote(t, "tg-1"); f != nil {
		t.Errorf("kept without a log: %+v", f)
	}
	_ = db.Close()
	if f := w.voiceNote(t, "tg-1"); f != nil {
		t.Errorf("kept without a database: %+v", f)
	}
}
