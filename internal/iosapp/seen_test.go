package iosapp_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

// second is long enough for what follows to count as written later.
const second = 1100 * time.Millisecond

// hooked is Telegram with a hook before a text is taken.
type hooked struct {
	telegram
	before func(text string) error
}

func (g *hooked) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	if g.before != nil {
		if err := g.before(d.Text); err != nil {
			return err
		}
	}
	return g.telegram.Deliver(ctx, op, d, turn)
}

// startWith starts a held run with another gateway for Telegram.
func (w *wisp) startWith(t *testing.T, g live.Gateway) {
	t.Helper()
	w.lm.AddGateway(g)
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
}

// allows is a brain whose job starts a worker, and tries to allow whatever it
// asks for, unless what it was told has a "no", and asks when it may not. Its
// other jobs tell their turn's number.
func allows(f *workers) *jobBrain {
	var others atomic.Int32
	return &jobBrain{fn: func(n int, env string, call callTool) {
		if strings.Contains(env, "other") {
			tell(call, fmt.Sprintf("Other %d.", others.Add(1)))
			return
		}
		if n == 1 {
			call("start_worker", map[string]any{"goal": "Deploy it."})
			tell(call, "Started.")
			return
		}
		in, _ := f.Get("")
		for _, p := range in.Pending {
			allow := !strings.Contains(env, ">no<")
			if out := call("decide_permission", map[string]any{"worker": "w-1", "permission": p.ID, "allow": allow}); strings.Contains(out, "needs the operator") {
				call("ask", map[string]any{"question": "May it do " + p.ID + "?", "urgency": "high", "permissions": []string{"w-1/" + p.ID}})
			}
		}
	}}
}

// asked asks for p and waits until its question is there in each of the places,
// the app when there is none.
func (w *wisp) asked(t *testing.T, f *workers, p string, places ...func() []string) {
	t.Helper()
	if len(places) == 0 {
		places = append(places, func() []string { return w.told(t) })
	}
	f.ask(p)
	for _, texts := range places {
		waitFor(t, "the question about "+p, func() bool { return slices.Contains(texts(), "May it do "+p+"?") })
	}
	time.Sleep(second)
}

// askedBoth is asked for a question that an earlier version asked on Telegram
// too.
func (w *wisp) askedBoth(t *testing.T, f *workers, p string) {
	t.Helper()
	w.asked(t, f, p)
	w.outside(t, "May it do "+p+"?")
	time.Sleep(second)
}

// greeted is passing for an operator who says "hello" in the app first, and so
// uses it.
func greeted() *model {
	m := passing()
	say := m.say
	m.say = func(id, text string) string {
		if text == "hello" {
			return echo(id, text)
		}
		return say(id, text)
	}
	return m
}

// outside leaves the open question q of one of the app's jobs as an update finds
// it that an earlier version asked in the app and on Telegram.
func (w *wisp) outside(t *testing.T, q string) {
	t.Helper()
	var s brain.SessionView
	waitFor(t, "the question in the app", func() bool {
		all := w.sessions()
		i := slices.IndexFunc(all, func(s brain.SessionView) bool {
			return s.Question != nil && s.Question.Text == q && len(s.Question.Seen) > 0
		})
		if i >= 0 {
			s = all[i]
		}
		return i >= 0
	})
	rows := w.rows(t)
	i := slices.IndexFunc(rows, func(r applog.Row) bool { return r.Re == s.Question.Note })
	err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
		j, err := tx.Job(s.Thread)
		if err != nil {
			return err
		}
		j.AskedOut = rows[i].ID
		return tx.SetJob(s.Thread, j)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.lm.Reported("me", "telegram_chat", s.Question.Note); err != nil {
		t.Fatal(err)
	}
}

// undecided checks that nothing more is decided than want.
func undecided(t *testing.T, f *workers, want ...string) {
	t.Helper()
	time.Sleep(500 * time.Millisecond)
	if got := f.decisions(); !slices.Equal(got, want) {
		t.Fatalf("decided %q, want %q", got, want)
	}
}

func decided(t *testing.T, f *workers, want ...string) {
	t.Helper()
	waitFor(t, strings.Join(want, ", "), func() bool { return len(f.decisions()) >= len(want) })
	undecided(t, f, want...)
}

// deploying is a run whose first request an earlier version asked about in both
// places. It was answered in the app, so that it still looks open on Telegram.
func deploying(t *testing.T, tg *hooked) (*wisp, *workers) {
	t.Helper()
	f := &workers{}
	w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f, held: true})
	w.startWith(t, tg)
	w.send(t, 1, "new deploy", 0)
	waitFor(t, "a start", func() bool { return slices.Contains(w.told(t), "Started.") })
	w.askedBoth(t, f, "p1")
	w.send(t, 2, "yes", 0)
	decided(t, f, "p1 true")
	return w, f
}

// TestUnseenOnTelegram: the second question is asked in the app only, and
// Telegram still shows the first one: a yes there allows nothing. One in the app
// does, and so does a reply that names the question.
func TestUnseenOnTelegram(t *testing.T) {
	t.Parallel()
	for _, reply := range []bool{false, true} {
		t.Run(fmt.Sprintf("a reply %v", reply), func(t *testing.T) {
			t.Parallel()
			tg := &hooked{}
			w, f := deploying(t, tg)
			w.asked(t, f, "p2")
			if slices.Contains(tg.sent(), "May it do p2?") {
				t.Fatal("it was asked on Telegram too")
			}
			w.on(t, "telegram_chat", "tg-1", "yes", "")
			undecided(t, f, "p1 true")
			time.Sleep(second)
			if reply {
				rows := w.rows(t)
				i := slices.IndexFunc(rows, func(r applog.Row) bool { return r.Text == "May it do p2?" })
				w.on(t, "telegram_chat", "tg-2", "yes", rows[i].Re)
			} else {
				w.send(t, 3, "yes", 0)
			}
			decided(t, f, "p1 true", "p2 true")
		})
	}
}

// slowNews is Telegram that takes each of texts only once its goOn is called; in
// tells that it has come. It is made after the run, whose stop waits for it.
func slowNews(t *testing.T, texts ...string) (tg *hooked, in map[string]chan struct{}, goOn map[string]func()) {
	t.Helper()
	in, goOn = map[string]chan struct{}{}, map[string]func(){}
	let := map[string]chan struct{}{}
	for _, s := range texts {
		in[s], let[s] = make(chan struct{}), make(chan struct{})
		goOn[s] = sync.OnceFunc(func() { close(let[s]) })
		t.Cleanup(goOn[s])
	}
	return &hooked{before: func(text string) error {
		if c := in[text]; c != nil {
			close(c)
			<-let[text]
		}
		return nil
	}}, in, goOn
}

// TestUnseenInTheApp: the second question waits behind other news of its turn
// that is slow to go out on Telegram, so the app doesn't have it: a yes there
// allows nothing.
func TestUnseenInTheApp(t *testing.T) {
	t.Parallel()
	f := &workers{}
	w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f, held: true})
	tg, in, goOn := slowNews(t, "Other 1.", "Other 2.")
	w.startWith(t, tg)
	w.send(t, 1, "new deploy", 0)
	waitFor(t, "a start", func() bool { return slices.Contains(w.told(t), "Started.") })
	w.askedBoth(t, f, "p1")
	w.on(t, "telegram_chat", "tg-1", "yes", "")
	decided(t, f, "p1 true")
	w.on(t, "telegram_chat", "tg-2", "new other", "")
	<-in["Other 1."]
	w.on(t, "telegram_chat", "tg-3", "new other", "")
	time.Sleep(300 * time.Millisecond)
	f.ask("p2")
	time.Sleep(300 * time.Millisecond)
	goOn["Other 1."]()
	<-in["Other 2."]
	time.Sleep(second)
	if slices.Contains(w.told(t), "May it do p2?") {
		t.Fatal("the app has the question")
	}
	w.send(t, 9, "yes", 0)
	undecided(t, f, "p1 true")
	goOn["Other 2."]()
	waitFor(t, "the question in the app", func() bool { return slices.Contains(w.told(t), "May it do p2?") })
	time.Sleep(second)
	w.send(t, 10, "yes", 0)
	decided(t, f, "p1 true", "p2 true")
}

// TestNoAgainstYes: a "no" in one place and a "yes" in the other. The first of
// them that can answer does; one from where the question can't be seen doesn't,
// and the job reads it before it decides.
func TestNoAgainstYes(t *testing.T) {
	t.Parallel()
	t.Run("no first", func(t *testing.T) {
		t.Parallel()
		w, f := deploying(t, &hooked{})
		w.askedBoth(t, f, "p2")
		w.on(t, "telegram_chat", "tg-1", "no", "")
		decided(t, f, "p1 true", "p2 false")
		w.send(t, 3, "yes", 0)
		undecided(t, f, "p1 true", "p2 false")
	})
	t.Run("a no from where it can't be seen", func(t *testing.T) {
		t.Parallel()
		w, f := deploying(t, &hooked{})
		w.asked(t, f, "p2")
		w.on(t, "telegram_chat", "tg-1", "no", "")
		decided(t, f, "p1 true", "p2 false") // the job may go by it
		if w.sessions()[0].Question == nil {
			t.Error("the no closed the question")
		}
	})
}

// TestWebChatOutside: Telegram is away, so a question of a job that was asked
// there is in the web chat, and a yes there counts from when it is, for an
// operator who uses the app too.
func TestWebChatOutside(t *testing.T) {
	t.Parallel()
	f := &workers{}
	w := run(t, seeded(t), greeted(), options{brain: allows(f), workers: f, held: true})
	web := webchat.New("web")
	w.lm.AddGateway(web)
	w.startWith(t, &live.Fallback{Of: "telegram", Web: web, Record: w.lm.Emit})
	out := func() (texts []string) {
		ms, _ := web.Messages("me", 0)
		for _, m := range ms {
			texts = append(texts, m.Text)
		}
		return texts
	}
	w.send(t, 1, "hello", 0)
	w.settled(t)
	w.on(t, "telegram_chat", "tg-0", "new deploy", "")
	waitFor(t, "a start", func() bool { return slices.Contains(out(), "Started.") })
	w.asked(t, f, "p1", out)
	w.on(t, "telegram_chat", "tg-1", "yes", "") // it is not there
	undecided(t, f)
	time.Sleep(second)
	w.on(t, "web_chat", "web-1", "yes", "")
	decided(t, f, "p1 true")
}

// TestTwoOperators: what one operator sees or says counts for no question of
// another's.
func TestTwoOperators(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Operators = append(d.Operators, persona.Operator{ID: "you", Name: "Kim Example"})
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	w := run(t, db, passing(), options{brain: asking(30)})
	send := func(op string, client int64, text string) {
		t.Helper()
		if _, _, err := w.app.Accept(t.Context(), op, applog.Send{ClientID: client, Chat: applog.QuickChat, Written: time.Now(), Text: text, Format: "plain"}); err != nil {
			t.Fatal(err)
		}
		w.gw.Wake(op)
	}
	open := func(op string) *brain.Question {
		for _, b := range w.lm.Brains() {
			if b.Operator == op && len(b.Sessions) > 0 {
				return b.Sessions[0].Question
			}
		}
		return nil
	}
	for _, op := range []string{"me", "you"} {
		send(op, 1, "new clean-up")
		waitFor(t, "a question in the app", func() bool { q := open(op); return q != nil && len(q.Seen) > 0 })
	}
	// Telegram has only the first operator's question.
	w.outside(t, "Delete it?")
	time.Sleep(second)
	if q := open("you"); len(q.Seen) != 1 {
		t.Fatalf("the other's question %+v", q)
	}
	say := func(op, id string) {
		if _, err := w.lm.Message(context.Background(), op, front.Msg{ID: id, Source: "telegram_chat", Text: "yes", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	say("you", "tg-1")
	time.Sleep(300 * time.Millisecond)
	if open("you") == nil || open("me") == nil {
		t.Fatal("a yes from where the question isn't closed one")
	}
	say("me", "tg-2")
	waitFor(t, "the first operator's answer", func() bool { return open("me") == nil })
	if open("you") == nil {
		t.Error("it closed the other operator's question")
	}
}

// TestKilledAfterTheQuestion: the app has the question as wisp is killed. After
// the restart words from Telegram leave it open, also when the kill came before
// the brain had saved that it was shown.
func TestKilledAfterTheQuestion(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]string{
		"saved":     "",
		"not saved": `UPDATE brain_sessions SET doc = json_remove(doc, '$.question.seen', '$.question.shown')`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			path := filepath.Join(t.TempDir(), "killed.db")
			w := run(t, db, passing(), options{brain: asking(30)})
			w.send(t, 1, "new clean-up", 0)
			w.heard(t, []string{"Delete it?"}, nil)
			waitFor(t, "a question that is saved", func() bool {
				s := w.sessions()
				return len(s) == 1 && s[0].State == brain.StateWaiting && len(s[0].Question.Seen) == 1
			})
			time.Sleep(100 * time.Millisecond)
			w.items.Flush()
			if err := db.Snapshot(context.Background(), path); err != nil {
				t.Fatal(err)
			}
			thread := w.sessions()[0].Thread
			w.stop(t)

			db = openDB(t, path)
			if prepare != "" {
				change(t, db, prepare)
			}
			b := asking(30)
			b.n = map[string]int{thread: 1}
			w = run(t, db, passing(), options{brain: b})
			if err := w.lm.Ensure(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the brain that knows of the app's copy", func() bool {
				s := w.sessions()
				return len(s) == 1 && s[0].Question != nil && len(s[0].Question.Seen) == 1
			})
			time.Sleep(second)
			w.answers(t, thread, "telegram_chat", time.Now())
			time.Sleep(second)
			q := w.sessions()[0].Question
			if q == nil || !q.ByPlace {
				t.Fatalf("a yes on Telegram: question %+v", q)
			}
			if _, ok := q.Seen["telegram"]; ok || q.Seen["ios"].IsZero() {
				t.Errorf("seen %v", q.Seen)
			}
			w.answers(t, thread, front.SourceApp, time.Now())
			waitFor(t, "the answer", func() bool { return w.sessions()[0].Question == nil })
		})
	}
}

// TestToldAfterAnotherStop: a start stored a question the app didn't have, and
// wisp stopped again before the brain was told. The next start tells it: words
// from before don't answer the question, later ones do.
func TestToldAfterAnotherStop(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	var w *wisp
	w = run(t, db, passing(), options{brain: asking(30), at: func(step string) {
		if step != "before delivery 1" {
			return
		}
		waitFor(t, "a question that is saved", func() bool {
			s := w.sessions()
			return len(s) == 1 && s[0].State == brain.StateWaiting
		})
		time.Sleep(100 * time.Millisecond)
		w.items.Flush()
		if err := db.Snapshot(context.Background(), path); err != nil {
			t.Error(err)
		}
	}})
	w.send(t, 1, "new clean-up", 0)
	w.heard(t, []string{"Delete it?"}, nil)
	thread := w.sessions()[0].Thread
	w.stop(t)

	time.Sleep(second)
	early := time.Now()
	time.Sleep(second)
	db = openDB(t, path)
	w = run(t, db, passing(), options{held: true})
	if err := w.gw.Start(t.Context(), absent{w.lm}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the question", func() bool { return len(w.told(t)) == 1 })
	w.stop(t)

	b := asking(30)
	b.n = map[string]int{thread: 1}
	w = run(t, db, passing(), options{brain: b})
	waitFor(t, "the brain that knows of the app's copy", func() bool {
		s := w.sessions()
		return len(s) == 1 && s[0].Question != nil && !s[0].Question.Seen["ios"].IsZero()
	})
	w.answers(t, thread, front.SourceApp, early)
	time.Sleep(second)
	if n := w.count(t, db, answered); n != 0 {
		t.Fatal("words from before the app had the question answered it")
	}
	w.answers(t, thread, front.SourceApp, time.Now())
	waitFor(t, "the answer", func() bool { return w.count(t, db, answered) == 1 })
}

// answers gives the brain a plain yes for a job, written on source at at: a
// restarted Front no longer has the thread the model would name.
func (w *wisp) answers(t *testing.T, thread, source string, at time.Time) {
	t.Helper()
	if err := w.lm.GiveTask(t.Context(), "me", front.Task{Re: fmt.Sprintf("%s-%d", source, at.UnixNano()), Thread: thread, Text: "yes", Said: "yes",
		At: at, Source: source}); err != nil {
		t.Fatal(err)
	}
}

// absent are assistants that aren't there.
type absent struct{ *live.Manager }

func (absent) Has(string) bool { return false }

// TestTwoTasksOfOneAnswer: the Front makes two tasks of a yes on Telegram to a
// question asked in both places. The job keeps its home.
func TestTwoTasksOfOneAnswer(t *testing.T) {
	t.Parallel()
	m := passing()
	say := m.say
	m.say = func(id, text string) string {
		if text == "yes" {
			return fmt.Sprintf(`<none re=%[1]q why="handed over"/><task re=%[1]q thread="t1">yes</task><task re=%[1]q thread="t1">and go on</task>`, id)
		}
		return say(id, text)
	}
	w := run(t, seeded(t), m, options{brain: asking(30)})
	w.send(t, 1, "new clean-up", 0)
	w.heard(t, []string{"Delete it?"}, nil)
	w.outside(t, "Delete it?")
	time.Sleep(second)
	w.on(t, "telegram_chat", "tg-1", "yes", "")
	waitFor(t, "what came of it", func() bool { return slices.Contains(w.told(t), "Deleted.") })
	time.Sleep(200 * time.Millisecond)
	if got := w.tg.sent(); len(got) != 0 {
		t.Errorf("Telegram was told %q", got)
	}
}

// TestWordsAfterTheQuestion: once a question asked in both places has run out,
// words on Telegram are no answer to it any more, and take the job there.
func TestWordsAfterTheQuestion(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Brain.AskWait = map[string]time.Duration{"normal": 2 * time.Second}
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	w := run(t, db, passing(), options{brain: asking(0)})
	w.send(t, 1, "new clean-up", 0)
	w.outside(t, "Delete it?")
	w.heard(t, []string{"Delete it?", "Dropped."}, nil)
	w.jobDone(t)
	w.on(t, "telegram_chat", "tg-1", "run it again", "")
	w.heard(t, []string{"Delete it?", "Dropped."}, []string{"Deleted."})
}

// TestStartWithAnUnreadableSetup: a message that waits is answered once the
// setup can be read again, without another send.
func TestStartWithAnUnreadableSetup(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{say: echo}, options{held: true})
	if _, _, err := w.app.Accept(t.Context(), "me", applog.Send{ClientID: 1, Chat: applog.QuickChat, Written: time.Now(), Text: "hello", Format: "plain"}); err != nil {
		t.Fatal(err)
	}
	unreadable(t, db, true)
	if err := w.gw.Start(t.Context(), w.lm); err == nil {
		t.Fatal("the setup could be read")
	}
	unreadable(t, db, false)
	w.heard(t, []string{"Re: hello"}, nil)
}

// unreadable takes the setup's table away, or puts it back.
func unreadable(t *testing.T, db *store.DB, is bool) {
	t.Helper()
	from, to := "resources", "resources_away"
	if !is {
		from, to = to, from
	}
	change(t, db, "ALTER TABLE "+from+" RENAME TO "+to)
}
