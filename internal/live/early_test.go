package live_test

import (
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// early starts the assistants while Telegram is connecting, and has the brain
// make news, which waits.
func early(t *testing.T) (*store.DB, *post, *newsroom, map[string]*teller) {
	t.Helper()
	db := startDB(t, "me")
	telegramSetup(t, db, true, "me")
	p := &post{}
	p.connecting.Store(true)
	fronts := quickTellers()
	w := startNews(t, db, p, fronts, nil)
	w.ask(t, "me")
	time.Sleep(300 * time.Millisecond) // it is waiting
	if news, web := p.news(), p.shown(); len(news)+len(web) != 0 {
		t.Fatalf("told while Telegram was connecting: %q, %q", news, web)
	}
	return db, p, w, fronts
}

// TestEarlyNewsWaitsForTelegram: what a job says while Telegram is connecting
// after a start arrives there; the operator is answered meanwhile.
func TestEarlyNewsWaitsForTelegram(t *testing.T) {
	_, p, w, _ := early(t)
	within(t, "a message", func() {
		if _, err := w.Message(t.Context(), "me", front.Msg{ID: "w-2", Source: "web_chat", Text: "hello"}); err != nil {
			t.Error(err)
		}
	})
	p.connecting.Store(false)
	waitFor(t, "the news", func() bool { return len(p.news()) > 0 })
	if web := p.shown(); len(web) != 0 {
		t.Errorf("the web chat got %q", web)
	}
}

// TestStopEndsEarlyWait: a stop ends that wait, and the news is told once
// after the restart.
func TestStopEndsEarlyWait(t *testing.T) {
	db, p, w, _ := early(t)
	within(t, "draining", w.Drain)
	w.stop(t)
	if news, web := p.news(), p.shown(); len(news)+len(web) != 0 {
		t.Fatalf("told by a stop: %q, %q", news, web)
	}
	p.connecting.Store(false)
	toldOnce(t, db, p, mine)
}

// TestSetupChangeEndsEarlyWait: so does a setup change; here the new setup has
// Telegram switched off, so the news is told then.
func TestSetupChangeEndsEarlyWait(t *testing.T) {
	db, p, w, _ := early(t)
	telegramSetup(t, db, false)
	within(t, "the change", func() { w.Changed(t.Context()) })
	waitFor(t, "the news", func() bool { return len(p.shown()) > 0 })
	time.Sleep(300 * time.Millisecond)
	if web := p.shown(); !slices.Equal(web, []string{mine}) {
		t.Errorf("the web chat got %q", web)
	}
}

// TestLateNewsDoesNotWait: past that time news goes to the web chat at once.
func TestLateNewsDoesNotWait(t *testing.T) {
	defer live.SetFirstWait(0)()
	db := startDB(t, "me")
	telegramSetup(t, db, true, "me")
	p := &post{}
	p.connecting.Store(true)
	w := startNews(t, db, p, quickTellers(), nil)
	w.ask(t, "me")
	waitFor(t, "the news", func() bool { return len(p.shown()) == 1 })
}
