package iosapp_test

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
)

// topic makes a topic by hand.
func (w *wisp) topic(t *testing.T, client int64, title string) int64 {
	t.Helper()
	c, _, err := w.app.CreateTopic(t.Context(), "me", client, title, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func (w *wisp) sendTo(t *testing.T, chat, client int64, text string, reply int64) applog.Accepted {
	t.Helper()
	a, _, err := w.app.Accept(t.Context(), "me", applog.Send{ClientID: client, Chat: chat, Written: time.Now(),
		Text: text, Format: "plain", ReplyTo: reply})
	if err != nil {
		t.Fatal(err)
	}
	w.gw.Wake("me")
	return a
}

func (w *wisp) rowsIn(t *testing.T, chat int64) []applog.Row {
	t.Helper()
	rows, _, err := w.app.History(t.Context(), "me", chat, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// toldIn are the texts of a chat's rows that aren't the operator's.
func (w *wisp) toldIn(t *testing.T, chat int64) func() []string {
	return func() []string {
		var out []string
		for _, r := range w.rowsIn(t, chat) {
			if r.From != applog.FromOperator {
				out = append(out, r.Text)
			}
		}
		return out
	}
}

// rowOf is the row of a chat whose text begins with start.
func (w *wisp) rowOf(t *testing.T, chat int64, start string) applog.Row {
	t.Helper()
	rows := w.rowsIn(t, chat)
	i := slices.IndexFunc(rows, func(r applog.Row) bool { return strings.HasPrefix(r.Text, start) })
	if i < 0 {
		t.Fatalf("no row %q in chat %d", start, chat)
	}
	return rows[i]
}

func still(texts []string) (n int) {
	for _, s := range texts {
		if strings.HasPrefix(s, "still open") {
			n++
		}
	}
	return n
}

// TestYesInAnotherTopic: a permission request is shown in one topic. A "yes" in
// another one, or in the Quick Chat, allows nothing, and the operator is told once
// where they wrote it. In its own topic it counts, and so does a reply to the
// question from anywhere.
func TestYesInAnotherTopic(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"a topic", "the Quick Chat"} {
		for _, end := range []string{"in its topic", "a reply"} {
			t.Run(from+", then "+end, func(t *testing.T) {
				t.Parallel()
				f := &workers{}
				w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f})
				a, other := w.topic(t, 101, "Kitchen"), int64(applog.QuickChat)
				if from == "a topic" {
					other = w.topic(t, 102, "Garden")
				}
				w.sendTo(t, a, 1, "new deploy", 0)
				waitFor(t, "a start", func() bool { return slices.Contains(w.toldIn(t, a)(), "Started.") })
				w.asked(t, f, "p1", w.toldIn(t, a))
				w.sendTo(t, other, 2, "yes", 0)
				reminded(t, "May it do p1?", w.toldIn(t, other))
				undecided(t, f)
				if n, here := still(w.toldIn(t, other)()), still(w.toldIn(t, a)()); n != 1 || here != 0 {
					t.Fatalf("told %d times there and %d times in the topic", n, here)
				}
				time.Sleep(second)
				if end == "a reply" {
					w.sendTo(t, other, 3, "yes", w.rowOf(t, a, "May it do p1?").ID)
				} else {
					w.sendTo(t, a, 3, "yes", 0)
				}
				decided(t, f, "p1 true")
			})
		}
	}
}

// TestYesAfterSorting: a question asked in a talk is shown in the talk's topic
// too, once it has one: a "yes" counts in either, also after a restart.
func TestYesAfterSorting(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "at once"
		if restart {
			name = "after a restart"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			f := &workers{}
			o := options{brain: allows(f), workers: f, talkEvery: 20 * time.Millisecond}
			w := run(t, db, passing(), o)
			if err := w.app.BeginTalks(t.Context(), "me"); err != nil {
				t.Fatal(err)
			}
			w.send(t, 1, "new deploy", 0)
			waitFor(t, "a start", func() bool { return slices.Contains(w.told(t), "Started.") })
			w.asked(t, f, "p1")
			var topic int64
			if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
				k, err := tx.OpenTalk()
				if err != nil {
					return err
				}
				return tx.EndTalk(k.ID)
			}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the talk's topic", func() bool {
				topic = w.rows(t)[0].Topic
				return topic != 0
			})
			if restart {
				w.stop(t)
				w = run(t, db, passing(), o)
			}
			waitFor(t, "the brain to know", func() bool {
				return slices.ContainsFunc(w.sessions(), func(s brain.SessionView) bool { return s.Question != nil && len(s.Question.Seen) == 2 })
			})
			time.Sleep(second)
			w.sendTo(t, topic, 2, "yes", 0)
			if restart { // the fake worker is gone with the first run's manager, its decisions aren't
				waitFor(t, "the answer", func() bool { return w.open() == "" })
				return
			}
			decided(t, f, "p1 true")
		})
	}
}

// TestAnsweredInItsTopic: a text, a voice message and a group sent to a topic are
// answered there, and so is what a job tells after a restart. The Quick Chat has
// none of it.
func TestAnsweredInItsTopic(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	h, _ := speechFor(t)
	w := run(t, db, &model{say: echo}, options{speech: h})
	topic := w.topic(t, 101, "Kitchen")
	text := w.sendTo(t, topic, 1, "hello", 0)
	voice := w.sendVoiceTo(t, "me", topic, 2)
	var parts []int64
	for i := range 2 {
		a, _, err := w.app.Accept(t.Context(), "me", applog.Send{ClientID: int64(3 + i), Chat: topic, Written: time.Now(),
			File: w.upload(t, "a.txt"), Group: applog.Group{Key: "g", Index: i, Size: 2}})
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, a.ID)
	}
	w.gw.Wake("me")
	w.settled(t)
	var to []int64
	for _, r := range w.rowsIn(t, topic) {
		if r.From != applog.FromOperator {
			to = append(to, r.ReplyTo)
			if r.Chat != topic {
				t.Errorf("a row of chat %d", r.Chat)
			}
		}
	}
	if !slices.Contains(to, text.ID) || !slices.Contains(to, voice.ID) || !slices.Contains(to, parts[0]) || len(to) != 3 {
		t.Errorf("answers to %v, want %d, %d and %d", to, text.ID, voice.ID, parts[0])
	}
	if rows := w.rows(t); len(rows) != 0 {
		t.Errorf("the Quick Chat has %+v", rows)
	}
	w.stop(t)

	// The job's turn is cut by a stop, and ends after the restart.
	held := idleBrain{}
	w = run(t, db, passing(), options{brain: held})
	asked := w.sendTo(t, topic, 9, "new clean-up", 0)
	waitFor(t, "a job", func() bool { return w.jobs() == 1 })
	w.settled(t)
	w.stop(t)
	w = run(t, db, passing(), options{brain: tells("All clean.")})
	waitFor(t, "the job's answer", func() bool { return slices.Contains(w.toldIn(t, topic)(), "All clean.") })
	if r := w.rowOf(t, topic, "All clean."); r.ReplyTo != asked.ID || len(w.rows(t)) != 0 {
		t.Errorf("%+v", r)
	}
}

// TestVoiceHoldsUpItsOwnChat: a voice message that is being transcribed in one
// topic holds up what follows it there, and nothing in another.
func TestVoiceHoldsUpItsOwnChat(t *testing.T) {
	t.Parallel()
	h, f := speechFor(t)
	f.set(func() { f.hearHang = 1 })
	w := run(t, seeded(t), &model{say: echo}, options{speech: h, hear: 3 * time.Second})
	one, two := w.topic(t, 101, "One"), w.topic(t, 102, "Two")
	w.sendVoiceTo(t, "me", one, 1)
	waitFor(t, "a transcript under way", func() bool { return f.heardCalls.Load() == 1 })
	w.sendTo(t, one, 2, "after it", 0)
	w.sendTo(t, two, 3, "meanwhile", 0)
	waitFor(t, "the answer in the other topic", func() bool { return slices.Contains(w.toldIn(t, two)(), "Re: meanwhile") })
	if got := w.toldIn(t, one)(); len(got) != 0 {
		t.Fatalf("the first topic was told %q", got)
	}
	w.settled(t)
	if got := w.toldIn(t, one)(); len(got) != 2 || got[1] != "Re: after it" {
		t.Errorf("the first topic was told %q", got)
	}
}

// TestTalkEndsByItself: a talk ends with nobody looking, what is said on Telegram
// neither begins nor extends one, and the Front is told of the talk before with
// the next message.
func TestTalkEndsByItself(t *testing.T) {
	t.Parallel()
	var ahead atomic.Int64
	m := &model{say: func(id, text string) string {
		if text == "over there" {
			return onTelegram(id, text)
		}
		return echo(id, text)
	}}
	db := seeded(t)
	o := options{talkEvery: 20 * time.Millisecond, now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }}
	w := run(t, db, m, o)
	if err := w.app.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	w.opened(t)
	w.on(t, "telegram_chat", "tg-1", "over there", "")
	waitFor(t, "the rows from Telegram", func() bool { return len(w.rows(t)) == 2 })
	if _, err := w.app.Still(t.Context(), "me"); !errors.Is(err, applog.ErrNoRow) {
		t.Fatalf("Telegram began a talk: %v", err)
	}
	first := w.send(t, 1, "Find two hotels", 0)
	w.settled(t)
	ahead.Store(int64(20 * time.Minute))
	w.on(t, "telegram_chat", "tg-2", "over there", "")
	waitFor(t, "the rows from Telegram", func() bool { return len(w.rows(t)) == 6 })
	if s, err := w.app.Still(t.Context(), "me"); err != nil || s.Quiet < 19*time.Minute {
		t.Fatalf("Telegram extended the talk: %+v, %v", s, err)
	}
	ahead.Store(int64(31 * time.Minute))
	waitFor(t, "the talk's topic", func() bool { return w.row(t, first.ID).Topic != 0 })
	topic := w.row(t, first.ID).Topic
	if rows := w.rowsIn(t, topic); len(rows) != 2 {
		t.Errorf("the topic has %+v", rows)
	}
	w.stop(t) // the next session has heard nothing
	w = run(t, db, m, o)
	next := w.send(t, 2, "and the second one?", 0)
	w.settled(t)
	if r := w.row(t, next.ID); r.Talk == w.row(t, first.ID).Talk || r.Topic != 0 {
		t.Errorf("the next message: %+v", r)
	}
	if env := m.sent(); strings.Count(env, `<earlier title="Find two hotels" `) != 1 || !strings.Contains(env, ">Re: Find two hotels</line>") {
		t.Errorf("the Front was sent\n%s", env)
	}
	w.sendTo(t, topic, 3, "cheaper ones", 0)
	w.sendTo(t, topic, 4, "by the river", 0)
	w.settled(t)
	if env := m.sent(); strings.Count(env, `<topic title="Find two hotels" `) != 1 || strings.Count(env, ` topic="Find two hotels" `) != 2 {
		t.Errorf("the Front was sent\n%s", env)
	}
}
