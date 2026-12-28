package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/pubsub"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// startsCounter counts the gateway's finished starts, which each log
// "telegram".
type startsCounter struct {
	slog.Handler
	n *atomic.Int32
}

func (h startsCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "telegram" {
		h.n.Add(1)
	}
	return nil
}

func (h startsCounter) Enabled(context.Context, slog.Level) bool { return true }

// A setup that doesn't load when the gateway is started is tried again until
// it does, and the health check says so meanwhile.
func TestStartTelegramRetries(t *testing.T) {
	for name, tc := range map[string]struct {
		// fails says whether the n-th load (from 1) after the failures began
		// fails while they last.
		fails   func(n int32) bool
		restart bool
	}{
		"its own load":             {fails: func(int32) bool { return true }},
		"the reload":               {fails: func(n int32) bool { return n%2 == 0 }},
		"its own load, restarting": {fails: func(int32) bool { return true }, restart: true},
		"the reload, restarting":   {fails: func(n int32) bool { return n%2 == 0 }, restart: true},
	} {
		t.Run(name, func(t *testing.T) {
			// No docker and no claude: an assistant that is started fails at
			// once, and the gateway is what is looked at here.
			t.Setenv("PATH", t.TempDir())
			db, err := openDB(t.Context(), storetest.Path(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			al, err := applog.Open(t.Context(), db, applog.Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = al.Close() })
			seed := setup.Default()
			seed.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
			if _, err := setup.Seed(t.Context(), setup.NewStores(db), seed, "test"); err != nil {
				t.Fatal(err)
			}
			var failing atomic.Bool
			var loads atomic.Int32
			load, first, most := telegramLoad, telegramRetryFirst, telegramRetryMax
			t.Cleanup(func() { telegramLoad, telegramRetryFirst, telegramRetryMax = load, first, most })
			telegramRetryFirst, telegramRetryMax = 10*time.Millisecond, 20*time.Millisecond
			telegramLoad = func(context.Context, *store.DB) (setup.Data, error) {
				if failing.Load() && tc.fails(loads.Add(1)) {
					return setup.Data{}, errors.New("the database is busy")
				}
				d := setup.Default()
				d.Telegram.Enabled = true
				return d, nil
			}
			failing.Store(!tc.restart)
			var starts atomic.Int32
			bus := pubsub.New[changefeed.Change]()
			svc, lm, stop := startTelegram(t.Context(), secretAccess{}, telegramParts{DB: db, DataDir: t.TempDir(),
				Voice: &voice.Holder{}, Items: trace.Discard, Bus: bus, App: iosapp.New(iosapp.Config{DB: db, App: al, Flush: func() {}}),
				Log: slog.New(startsCounter{Handler: slog.DiscardHandler, n: &starts})})
			defer stop()
			check := telegramCheck(svc)
			shown := func() bool {
				err := check.Func(t.Context())
				return err != nil && strings.Contains(err.Error(), "the database is busy")
			}
			if tc.restart {
				waitFor(t, "the first start", func() bool { return starts.Load() == 1 })
				failing.Store(true)
				bus.Publish("setup", changefeed.Change{Type: setup.KindSettings, ID: setup.SettingsTelegram})
			}
			waitFor(t, "the failure in the health check", shown)
			// It goes on failing, and saying so.
			seen := loads.Load()
			waitFor(t, "more tries", func() bool { return loads.Load() >= seen+4 })
			if !shown() {
				t.Error("the failure left the health check while it lasts")
			}
			before := starts.Load()
			failing.Store(false)
			waitFor(t, "a start", func() bool { return starts.Load() > before && !shown() })
			if !lm.Running() {
				t.Error("the assistants didn't start")
			}
			if st := svc.Status().State; st != "not_configured" {
				t.Errorf("telegram is %s", st)
			}
			time.Sleep(10 * telegramRetryMax)
			if got := starts.Load(); got != before+1 {
				t.Errorf("started %d times after the failure was over", got-before)
			}
		})
	}
}

// waitFor polls until ok, and fails the test when it doesn't come.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s", what)
		}
	}
}
