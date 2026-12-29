package iosapp_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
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

// TestLateYesFromATopic: a question is shown in the Quick Chat, stored as before
// there were topics. A "yes" in a topic reaches the brain only after a restart: it
// is still one from the topic, and answers nothing. One in the Quick Chat does.
func TestLateYesFromATopic(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	var armed atomic.Bool
	w := run(t, db, passing(), options{brain: asking(30), at: func(step string) {
		if step == "answer written" && armed.Swap(false) {
			if err := db.Snapshot(context.Background(), path); err != nil {
				t.Error(err)
			}
		}
	}})
	w.send(t, 1, "new clean-up", 0)
	waitFor(t, "the question", func() bool {
		return slices.ContainsFunc(w.sessions(), func(s brain.SessionView) bool { return s.Question != nil && len(s.Question.Seen) > 0 })
	})
	s := w.sessions()[0]
	if _, ok := s.Question.Seen["ios"]; !ok || len(s.Question.Seen) != 1 {
		t.Fatalf("seen in %v", s.Question.Seen)
	}
	topic := w.topic(t, 101, "Kitchen")
	time.Sleep(second)
	w.items.Flush()
	armed.Store(true)
	w.sendTo(t, topic, 2, "yes", 0)
	w.settled(t)
	w.stop(t)

	b := asking(30)
	b.n = map[string]int{s.Thread: 1}
	w = run(t, openDB(t, path), passing(), options{brain: b})
	reminded(t, "Delete it?", w.toldIn(t, topic))
	if w.open() != "Delete it?" {
		t.Fatal("a yes in the topic answered it")
	}
	time.Sleep(second)
	w.send(t, 3, "yes", 0)
	waitFor(t, "the answer", func() bool { return slices.Contains(w.told(t), "Deleted.") })
}

// TestDeletedTopicClosesItsQuestion: nobody can see the question of a deleted
// topic any more, so no "yes" answers it, wherever it was shown.
func TestDeletedTopicClosesItsQuestion(t *testing.T) {
	t.Parallel()
	const withdrawn = `type = 'brain.ask_end' AND json_extract(data, '$.outcome') = 'dropped'`
	for _, sorted := range []bool{false, true} {
		name := "of a topic"
		if sorted {
			name = "of the Quick Chat too"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			f := &workers{}
			w := run(t, db, passing(), options{brain: allows(f), workers: f, talkEvery: 20 * time.Millisecond})
			topic := int64(applog.QuickChat)
			if sorted {
				if err := w.app.BeginTalks(t.Context(), "me"); err != nil {
					t.Fatal(err)
				}
			} else {
				topic = w.topic(t, 101, "Kitchen")
			}
			first := w.sendTo(t, topic, 1, "new deploy", 0)
			waitFor(t, "a start", func() bool { return slices.Contains(w.toldIn(t, topic)(), "Started.") })
			w.asked(t, f, "p1", w.toldIn(t, topic))
			if sorted {
				if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
					k, err := tx.OpenTalk()
					if err != nil {
						return err
					}
					return tx.EndTalk(k.ID)
				}); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the brain to know", func() bool {
					topic = w.row(t, first.ID).Topic
					return slices.ContainsFunc(w.sessions(), func(s brain.SessionView) bool { return s.Question != nil && len(s.Question.Seen) == 2 })
				})
			}
			time.Sleep(second)
			if err := w.app.DeleteTopic(t.Context(), "me", topic); err != nil {
				t.Fatal(err)
			}
			w.send(t, 2, "yes", 0)
			waitFor(t, "the end of the question", func() bool { return count(t, db, withdrawn) == 1 })
			undecided(t, f)
		})
	}
	// The start closes the question, and its job says so. The "yes" can reach the
	// Front before that word or after it.
	for _, first := range []bool{true, false} {
		name := "after a restart, the job's word first"
		if first {
			name = "after a restart, the yes first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			w := run(t, db, passing(), options{brain: asking(30)})
			topic := w.topic(t, 101, "Kitchen")
			w.sendTo(t, topic, 1, "new clean-up", 0)
			waitFor(t, "the question", func() bool { return slices.Contains(w.toldIn(t, topic)(), "Delete it?") })
			waitFor(t, "the brain to know", func() bool { return len(w.sessions()[0].Question.Seen) == 1 })
			thread := w.sessions()[0].Thread
			w.stop(t)
			w = run(t, db, passing(), options{held: true}) // stopped before the brain hears of it
			if err := w.app.DeleteTopic(t.Context(), "me", topic); err != nil {
				t.Fatal(err)
			}
			w.stop(t)
			b := asking(30)
			b.n = map[string]int{thread: 1}
			goOn := make(chan struct{})
			job := b.fn
			b.fn = func(n int, env string, call callTool) {
				select {
				case <-goOn:
				case <-t.Context().Done():
				}
				job(n, env, call)
			}
			w = run(t, db, passing(), options{brain: b})
			dropped := func() bool { return slices.Contains(w.told(t), "Dropped.") }
			if first {
				w.send(t, 2, "yes", 0)
				w.settled(t)
				close(goOn)
				waitFor(t, "word of it", dropped)
			} else {
				close(goOn)
				waitFor(t, "word of it", dropped)
				w.send(t, 2, "yes", 0)
				waitFor(t, "a turn for the yes", func() bool { return b.turns.Load() == 2 })
				w.settled(t)
			}
			if n := count(t, db, withdrawn); n != 1 {
				t.Errorf("%d questions closed", n)
			}
			if n := count(t, db, answered); n != 0 {
				t.Errorf("%d questions answered", n)
			}
		})
	}
}

// TestDeletedWhileTheFrontAnswers: the dispatcher waits for the Front's turn, so
// the question of a topic deleted meanwhile is closed as the turn hands its tasks
// over: the "yes" doesn't answer it.
func TestDeletedWhileTheFrontAnswers(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	m := passing()
	var hold atomic.Bool
	entered, release := make(chan struct{}, 1), make(chan struct{})
	m.before = func(ctx context.Context) error {
		if hold.Load() {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil
	}
	w := run(t, db, m, options{brain: asking(30), talkEvery: 20 * time.Millisecond})
	if err := w.app.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	first := w.send(t, 1, "new clean-up", 0)
	waitFor(t, "the question", func() bool { return slices.Contains(w.told(t), "Delete it?") })
	if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
		k, err := tx.OpenTalk()
		if err != nil {
			return err
		}
		return tx.EndTalk(k.ID)
	}); err != nil {
		t.Fatal(err)
	}
	var topic int64
	waitFor(t, "the brain to know", func() bool {
		topic = w.row(t, first.ID).Topic
		return topic != 0 && len(w.sessions()[0].Question.Seen) == 2
	})
	time.Sleep(second) // a "yes" counts only for what had arrived
	hold.Store(true)
	w.send(t, 2, "yes", 0)
	<-entered
	hold.Store(false)
	if err := w.app.DeleteTopic(t.Context(), "me", topic); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitFor(t, "word of it", func() bool { return slices.Contains(w.told(t), "Dropped.") })
	if n := count(t, db, answered); n != 0 {
		t.Errorf("%d questions answered", n)
	}
}

// TestSortedOverARestart: a stop during the model's call, and the next start
// sorts the talk, once.
func TestSortedOverARestart(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	var calls atomic.Int32
	hang := func(ctx context.Context, _, _, _ string) (string, float64, error) {
		calls.Add(1)
		<-ctx.Done()
		return "", 0, ctx.Err()
	}
	w := run(t, db, &model{say: echo}, options{sorter: hang, talkEvery: 20 * time.Millisecond})
	if err := w.app.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	first := w.send(t, 1, "hello", 0)
	w.settled(t)
	if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
		k, err := tx.OpenTalk()
		if err != nil {
			return err
		}
		return tx.EndTalk(k.ID)
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the call", func() bool { return calls.Load() == 1 })
	// A message goes while the model is asked, and begins another talk.
	w.send(t, 2, "and now?", 0)
	w.settled(t)
	w.stop(t)
	answer := func(context.Context, string, string, string) (string, float64, error) {
		calls.Add(1)
		return `{"keep":true,"title":"A greeting"}`, 0, nil
	}
	w = run(t, db, &model{say: echo}, options{sorter: answer, talkEvery: 20 * time.Millisecond})
	waitFor(t, "the topic", func() bool { return w.row(t, first.ID).Topic != 0 })
	time.Sleep(100 * time.Millisecond) // a few looks more
	talks, err := w.app.Talks(t.Context(), "me", 10)
	if err != nil || len(talks) != 1 || talks[0].Title != "A greeting" || talks[0].Tries != 2 || calls.Load() != 2 {
		t.Errorf("%d calls, %+v, %v", calls.Load(), talks, err)
	}
}

// TestTopicWithoutTitle: it has the first words of its first message at once,
// and the model's title after the answer.
func TestTopicWithoutTitle(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	release := make(chan struct{})
	name := func(ctx context.Context, _, _, _ string) (string, float64, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return `{"keep":true,"title":"Garden shed"}`, 0, nil
	}
	w := run(t, db, &model{say: echo}, options{sorter: name, talkEvery: 20 * time.Millisecond})
	topic := w.topic(t, 101, "")
	w.sendTo(t, topic, 1, "a shed for the tools", 0)
	title := func() string {
		s, err := w.app.TopicSnapshot(t.Context(), "me", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range s.Chats {
			if c.ID == topic {
				return c.Topic.Title
			}
		}
		return ""
	}
	waitFor(t, "the first words", func() bool { return title() == "a shed for the tools" })
	close(release)
	waitFor(t, "the title", func() bool { return title() == "Garden shed" })
}

// TestUnseen: a question is closed only when no channel but the app has it.
func TestUnseen(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{}, options{held: true})
	ask := func(note string, places ...string) brain.SessionView {
		seen := map[string]time.Time{}
		for _, p := range places {
			seen[p] = time.Now()
		}
		return brain.SessionView{Question: &brain.Question{Note: note, Seen: seen}}
	}
	got, err := w.gw.Unseen(t.Context(), "me", []brain.SessionView{
		{},
		ask("n-nowhere"),
		ask("n-app", front.ChannelApp, front.InChat(front.ChannelApp, 7)),
		ask("n-telegram-too", front.InChat(front.ChannelApp, 7), "telegram"),
		ask("n-telegram", "telegram"),
	})
	if err != nil || !slices.Equal(got, []string{"n-app"}) {
		t.Errorf("unseen: %v, %v", got, err)
	}
}

// TestTaskRowOfATopic: the row of a task is where it was asked, also while the job
// has no home yet.
func TestTaskRowOfATopic(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	innerLog(t, db, time.Now().Add(-time.Minute))
	w := run(t, db, &model{}, options{held: true})
	topic := w.topic(t, 101, "Kitchen")
	asked := w.sendTo(t, topic, 1, "roses", 0)
	ref := w.rowsIn(t, topic)[0].Ref
	w.stop(t)
	insert(t, db, tasked(time.Now(), front.SourceApp, ref, "Find out.", true))
	w = run(t, db, &model{say: echo}, options{})
	waitFor(t, "the task", func() bool {
		rows, _, err := w.app.AllHistory(t.Context(), "me", topic, 0, 200)
		return err == nil && slices.ContainsFunc(rows, func(r applog.Row) bool { return r.Kind == applog.KindTask && r.ReplyTo == asked.ID })
	})
}

// TestLineInItsTalk: the line that says that a message wasn't answered is part of
// the message's talk.
func TestLineInItsTalk(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{say: echo}, options{held: true})
	if err := w.app.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	sent := w.send(t, 1, "hello", 0)
	if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
		return tx.Change(sent.ID, func(r *applog.Row) { r.Tries = 3 })
	}); err != nil {
		t.Fatal(err)
	}
	w.stop(t)
	w = run(t, db, &model{say: echo}, options{})
	w.settled(t)
	if rows := w.rows(t); len(rows) != 2 || rows[0].Talk == 0 || rows[1].Talk != rows[0].Talk {
		t.Errorf("%+v", rows)
	}
}
