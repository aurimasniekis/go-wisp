package iosapp_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// Voice messages of jobs with a home (docs/ios-app.md, "Text or voice" and
// "Answers stay in the app").

// holdSpeech makes speaking wait until the returned function is called.
func holdSpeech(t *testing.T, f *fakeSpeech) func() {
	t.Helper()
	hold := make(chan struct{})
	f.set(func() { f.hold = hold })
	let := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(let)
	return let
}

func voiceRow(rows []applog.Row, text string) bool {
	return slices.ContainsFunc(rows, func(r applog.Row) bool { return r.Text == text && r.Attachment != nil && r.Attachment.Kind == "voice" })
}

// TestQuestionBeingSpoken: a job asked by voice asks by voice. Its question
// counts in the app from when the voice message is there: a yes written while it
// is being made allows nothing.
func TestQuestionBeingSpoken(t *testing.T) {
	t.Parallel()
	h, sp := speechFor(t)
	sp.set(func() { sp.heard = "new deploy" })
	f := &workers{}
	w := run(t, seeded(t), passing(), options{brain: allows(f), workers: f, speech: h})
	w.sendVoice(t, "me", 1)
	waitFor(t, "a start, as a voice message", func() bool { return voiceRow(w.rows(t), "Started.") })
	let := holdSpeech(t, sp)
	f.ask("p1")
	waitFor(t, "the question on Telegram", func() bool { return slices.Contains(w.tg.sent(), "May it do p1?") })
	time.Sleep(second)
	w.send(t, 2, "yes", 0)
	time.Sleep(second)
	if slices.Contains(w.told(t), "May it do p1?") {
		t.Fatal("the app has the question")
	}
	let()
	waitFor(t, "the question, as a voice message", func() bool { return voiceRow(w.rows(t), "May it do p1?") })
	w.settled(t)
	undecided(t, f)
	time.Sleep(second)
	w.send(t, 3, "yes", 0)
	decided(t, f, "p1 true")
}

// TestQuestionOnlyInTheApp: a setup that names the app for news asks only there.
// While the question is being spoken nobody can have seen it, so a yes from
// Telegram allows nothing either; afterwards it does, as of any question with one
// place.
func TestQuestionOnlyInTheApp(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	newsToTheApp(t, db)
	h, sp := speechFor(t)
	let := holdSpeech(t, sp)
	f := &workers{}
	m := passing()
	m.noteText = func(id, text string) string {
		to := front.SourceApp
		if strings.Contains(text, "May it") {
			to = front.SourceAppVoice
		}
		return fmt.Sprintf(`<send to="%s" re=%q>%s</send>`, to, id, text)
	}
	w := run(t, db, m, options{brain: allows(f), workers: f, speech: h})
	w.on(t, "telegram_chat", "tg-1", "new deploy", "")
	waitFor(t, "a start", func() bool { return slices.Contains(w.told(t), "Started.") })
	f.ask("p1")
	waitFor(t, "the question being spoken", func() bool { return sp.sayCalls.Load() == 1 })
	time.Sleep(second)
	w.on(t, "telegram_chat", "tg-2", "yes", "")
	undecided(t, f)
	let()
	waitFor(t, "the question", func() bool { return voiceRow(w.rows(t), "May it do p1?") })
	time.Sleep(second)
	w.on(t, "telegram_chat", "tg-3", "yes", "")
	decided(t, f, "p1 true")
}

// TestSpokenNewsOverAStop: a job's spoken answer is being made and another job's
// text waits behind it. A stop then, and a kill, leave both to the next start,
// which stores each once, in order.
func TestSpokenNewsOverAStop(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	h, sp := speechFor(t)
	sp.set(func() { sp.heard, sp.sayHang = "new roses", true })
	written := make(chan struct{})
	b := &jobBrain{fn: func(_ int, env string, call callTool) {
		if strings.Contains(env, "roses") {
			tell(call, "Spoken.")
			return
		}
		<-written
		tell(call, "Written.")
	}}
	w := run(t, db, passing(), options{brain: b, speech: h})
	write := sync.OnceFunc(func() { close(written) })
	t.Cleanup(write)
	w.send(t, 1, "new list", 0)
	w.settled(t)
	w.sendVoice(t, "me", 2)
	waitFor(t, "an answer being spoken", func() bool { return sp.sayCalls.Load() == 1 })
	write()
	waitFor(t, "the text behind it", func() bool { return w.count(t, db, `type = 'front.block' AND data LIKE '%Written.%'`) == 1 })
	w.jobDone(t)
	if got := w.told(t); len(got) != 0 {
		t.Fatalf("told %q", got)
	}
	killed := filepath.Join(filepath.Dir(db.Path()), "killed.db") // with the files
	if err := db.Snapshot(context.Background(), killed); err != nil {
		t.Fatal(err)
	}
	w.stop(t)
	sp.set(func() { sp.sayHang = false })
	for name, db := range map[string]string{"a stop": db.Path(), "a kill": killed} {
		for range 2 {
			w := run(t, openDB(t, db), passing(), options{brain: tells("More."), speech: h})
			waitFor(t, "both after "+name, func() bool { return len(w.told(t)) >= 2 })
			time.Sleep(100 * time.Millisecond)
			if got := w.told(t); !slices.Equal(got, []string{"Spoken.", "Written."}) || !voiceRow(w.rows(t), "Spoken.") {
				t.Errorf("after %s: %q", name, got)
			}
			w.stop(t)
		}
	}
}
