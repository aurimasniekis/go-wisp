package iosapp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// open is the open question of any job, as its text; "" without one.
func (w *wisp) open() string {
	for _, s := range w.sessions() {
		if s.Question != nil {
			return s.Question.Text
		}
	}
	return ""
}

// reminded waits until texts has the note that says that q is still open.
func reminded(t *testing.T, q string, texts func() []string) {
	t.Helper()
	waitFor(t, "word that it is still open: "+q, func() bool {
		return slices.ContainsFunc(texts(), func(s string) bool { return strings.HasPrefix(s, "still open: "+q) })
	})
}

// TestYesInTheOldHome: a question that an earlier version asked in both places was answered on Telegram,
// and the job moved there. The app still shows it: a plain yes there doesn't
// allow what the job asks next, on Telegram only. The operator is told so in the
// app, and a reply to that counts.
func TestYesInTheOldHome(t *testing.T) {
	t.Parallel()
	f := &workers{}
	w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f, held: true})
	tg := &hooked{}
	w.startWith(t, tg)
	w.send(t, 1, "new deploy", 0)
	waitFor(t, "a start", func() bool { return slices.Contains(w.told(t), "Started.") })
	w.askedBoth(t, f, "p1")
	w.on(t, "telegram_chat", "tg-1", "yes", "")
	decided(t, f, "p1 true")
	time.Sleep(second)
	w.on(t, "telegram_chat", "tg-2", "carry on with it", "")
	time.Sleep(300 * time.Millisecond)
	f.ask("p2")
	waitFor(t, "the second question", func() bool { return slices.Contains(tg.sent(), "May it do p2?") })
	time.Sleep(second)
	w.send(t, 5, "yes", 0)
	undecided(t, f, "p1 true")
	if slices.Contains(w.told(t), "May it do p2?") {
		t.Fatal("the app has the second question")
	}
	reminded(t, "May it do p2?", func() []string { return w.told(t) })
	time.Sleep(second)
	rows := w.rows(t)
	i := slices.IndexFunc(rows, func(r applog.Row) bool { return strings.HasPrefix(r.Text, "still open") })
	w.send(t, 6, "yes", rows[i].ID)
	decided(t, f, "p1 true", "p2 true")
}

// TestReplyKeepsTheJob: an earlier version asked a question in the app and on
// Telegram. Words on Telegram came before the question did, so they left it open. A reply there to the question, or to the note that says that it
// is still open, answers it and leaves the job in the app.
func TestReplyKeepsTheJob(t *testing.T) {
	t.Parallel()
	for _, to := range []string{"question", "reminder"} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			w := run(t, seeded(t), passing(), options{brain: asking(30)})
			w.send(t, 1, "new clean-up", 0)
			w.outside(t, "Delete it?")
			reply := w.sessions()[0].Question.Note
			if _, err := w.lm.Message(context.Background(), "me", front.Msg{ID: "tg-1", Source: "telegram_chat", Text: "hurry", At: time.Now().Add(-time.Minute)}); err != nil {
				t.Fatal(err)
			}
			reminded(t, "Delete it?", func() []string { return w.told(t) })
			if to == "reminder" {
				rows := w.rows(t)
				reply = rows[slices.IndexFunc(rows, func(r applog.Row) bool { return strings.HasPrefix(r.Text, "still open") })].Re
			}
			time.Sleep(second)
			w.on(t, "telegram_chat", "tg-2", "yes", reply)
			waitFor(t, "the answer", func() bool { return w.open() == "" })
			// The job's home is set before the brain gets the answer.
			if home, err := w.gw.Home(t.Context(), "me", w.sessions()[0].Thread); err != nil || home != front.SourceApp {
				t.Errorf("the job moved: home %q, %v", home, err)
			}
		})
	}
}

// twoJobs is a brain whose jobs each ask one question and then are done, and a
// Front that hands "forb …" to the second job.
func twoJobs() (*jobBrain, *model) {
	b := &jobBrain{fn: func(n int, env string, call callTool) {
		name := "A"
		if strings.Contains(env, "bjob") {
			name = "B"
		}
		if n == 1 {
			call("ask", map[string]any{"question": "Question " + name + "?", "urgency": "high"})
			return
		}
		tell(call, "Done "+name+".")
	}}
	m := passing()
	say := m.say
	m.say = func(id, text string) string {
		if strings.HasPrefix(text, "forb") {
			return strings.Replace(say(id, text), `"t1"`, `"t2"`, 1)
		}
		return say(id, text)
	}
	return b, m
}

// TestYesToAnotherJob: an earlier version asked about job A in both places, and it is answered. Job
// B's question is not where A's still looks open: a plain yes there is none to B,
// and the operator learns it there.
func TestYesToAnotherJob(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, tg *hooked) *wisp {
		b, m := twoJobs()
		w := run(t, seeded(t), m, options{brain: b, held: true})
		w.startWith(t, tg)
		w.send(t, 1, "new ajob", 0)
		w.outside(t, "Question A?")
		time.Sleep(second)
		return w
	}
	t.Run("in the app", func(t *testing.T) {
		t.Parallel()
		tg := &hooked{}
		w := start(t, tg)
		w.on(t, "telegram_chat", "tg-1", "yes", "")
		waitFor(t, "the end of A", func() bool { return slices.Contains(w.told(t), "Done A.") })
		w.on(t, "telegram_chat", "tg-2", "new bjob", "")
		waitFor(t, "question B", func() bool { return slices.Contains(tg.sent(), "Question B?") })
		time.Sleep(second)
		w.send(t, 7, "forb yes", 0)
		reminded(t, "Question B?", func() []string { return w.told(t) })
		if w.open() != "Question B?" {
			t.Error("a yes in the app answered B, which it never had")
		}
	})
	t.Run("on Telegram, where B failed", func(t *testing.T) {
		t.Parallel()
		tg := &hooked{before: func(text string) error {
			if text == "Question B?" {
				return errors.New("the network is down")
			}
			return nil
		}}
		w := start(t, tg)
		w.send(t, 2, "yes", 0)
		waitFor(t, "the end of A", func() bool { return slices.Contains(w.told(t), "Done A.") })
		w.on(t, "telegram_chat", "tg-2", "new bjob", "")
		waitFor(t, "question B", func() bool { return w.open() == "Question B?" })
		time.Sleep(second)
		w.on(t, "telegram_chat", "tg-3", "forb yes", "")
		reminded(t, "Question B?", tg.sent)
		if w.open() != "Question B?" {
			t.Error("a yes on Telegram answered B, which never came there")
		}
	})
}

// TestReminderWhereTheyWrote: a permission question of the app's job is asked in
// the app only. A yes on Telegram allows nothing and takes the job there, so the
// operator is told there, and only there, that the question is still open. A
// reply to that note allows it.
func TestReminderWhereTheyWrote(t *testing.T) {
	t.Parallel()
	f := &workers{}
	w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f})
	w.send(t, 1, "new deploy", 0)
	w.heard(t, []string{"Started."}, nil)
	w.asked(t, f, "p1")
	w.heard(t, []string{"Started.", "May it do p1?"}, nil)
	w.on(t, "telegram_chat", "tg-1", "yes", "")
	reminded(t, "May it do p1?", w.tg.sent)
	undecided(t, f)
	if got := w.told(t); len(got) != 2 {
		t.Errorf("the app was told %q", got)
	}
	s := w.sessions()[0].Question
	time.Sleep(second)
	w.on(t, "telegram_chat", "tg-2", "yes", s.Reminders[0])
	decided(t, f, "p1 true")
}

// TestNeverUsedTheApp: the setup has the app's sources, and the operator never
// sent anything from it: a plain yes counts wherever they write it.
func TestNeverUsedTheApp(t *testing.T) {
	t.Parallel()
	f := &workers{}
	w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f, held: true})
	tg := &hooked{}
	w.startWith(t, tg)
	w.on(t, "telegram_chat", "tg-1", "new deploy", "")
	waitFor(t, "a start", func() bool { return slices.Contains(tg.sent(), "Started.") })
	f.ask("p1")
	waitFor(t, "the question", func() bool { return slices.Contains(tg.sent(), "May it do p1?") })
	time.Sleep(second)
	w.on(t, "web_chat", "web-1", "yes", "")
	decided(t, f, "p1 true")
}

// TestFirstMessageFromTheApp: with the operator's first message from the app its
// questions count by place, those too that were asked before it.
func TestFirstMessageFromTheApp(t *testing.T) {
	t.Parallel()
	f := &workers{}
	w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f, held: true})
	tg := &hooked{}
	w.startWith(t, tg)
	w.on(t, "telegram_chat", "tg-1", "new deploy", "")
	waitFor(t, "a start", func() bool { return slices.Contains(tg.sent(), "Started.") })
	f.ask("p1")
	waitFor(t, "the question", func() bool { return slices.Contains(tg.sent(), "May it do p1?") })
	time.Sleep(second)
	w.send(t, 1, "yes", 0)
	undecided(t, f)
	reminded(t, "May it do p1?", func() []string { return w.told(t) })
	time.Sleep(second)
	w.on(t, "web_chat", "web-1", "yes", "")
	undecided(t, f)
	time.Sleep(second)
	w.on(t, "telegram_chat", "tg-2", "yes", "")
	decided(t, f, "p1 true")
}

// TestUsedTheAppLongAgo: the messages from the app were removed, and wisp was
// started anew: questions still count by place.
func TestUsedTheAppLongAgo(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{say: echo}, options{})
	w.send(t, 1, "hello", 0)
	w.settled(t)
	if _, err := w.app.RemoveBefore(t.Context(), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if rows := w.rows(t); len(rows) != 0 {
		t.Fatalf("%d rows left", len(rows))
	}
	w.stop(t)

	db = openDB(t, db.Path())
	w = run(t, db, passing(), options{brain: asking(30), held: true})
	tg := &hooked{}
	w.startWith(t, tg)
	w.on(t, "telegram_chat", "tg-1", "new clean-up", "")
	waitFor(t, "the question", func() bool { return slices.Contains(tg.sent(), "Delete it?") })
	time.Sleep(second)
	w.on(t, "web_chat", "web-1", "yes", "")
	reminded(t, "Delete it?", tg.sent)
	if w.open() == "" {
		t.Fatal("a yes from the web chat answered it")
	}
	time.Sleep(second)
	w.on(t, "telegram_chat", "tg-2", "yes", "")
	waitFor(t, "the answer", func() bool { return w.open() == "" })
}

// TestSetupChangeInADelivery: a question waits behind slow news on Telegram as a
// setup change begins. It arrives, in the app or on Telegram, while the assistant
// is replaced, and the new one knows it: a plain yes there answers the question.
func TestSetupChangeInADelivery(t *testing.T) {
	t.Parallel()
	for _, source := range []string{front.SourceApp, "telegram_chat"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			f := &workers{}
			w := run(t, db, greeted(), options{brain: allows(f), workers: f, held: true})
			tg, in, goOn := slowNews(t, "Other 1.", "Other 2.")
			w.startWith(t, tg)
			there := tg.sent
			if source == front.SourceApp {
				there = func() []string { return w.told(t) }
				w.send(t, 1, "new deploy", 0)
			} else {
				w.send(t, 1, "hello", 0) // they use the app
				w.settled(t)
				w.on(t, source, "tg-0", "new deploy", "")
			}
			waitFor(t, "a start", func() bool { return slices.Contains(there(), "Started.") })
			w.on(t, "telegram_chat", "tg-1", "new other", "")
			<-in["Other 1."]
			w.on(t, "telegram_chat", "tg-2", "new other", "")
			time.Sleep(300 * time.Millisecond)
			f.ask("p1")
			time.Sleep(300 * time.Millisecond)
			goOn["Other 1."]()
			<-in["Other 2."]
			d, err := setup.Load(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			d.Operators[0].CallAs = "Sam"
			if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
				t.Fatal(err)
			}
			changed := make(chan struct{})
			go func() { defer close(changed); w.lm.Changed(context.Background()) }()
			time.Sleep(300 * time.Millisecond)
			goOn["Other 2."]()
			within(t, 30*time.Second, "the setup change", func() { <-changed })
			waitFor(t, "the question", func() bool { return slices.Contains(there(), "May it do p1?") })
			time.Sleep(second)
			if w.open() == "" {
				t.Fatal("the question is gone")
			}
			for _, s := range w.sessions() {
				if s.Question != nil {
					w.answers(t, s.Thread, source, time.Now())
				}
			}
			waitFor(t, "the answer", func() bool { return w.open() == "" })
		})
	}
}
