package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/pubsub"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// An assistant that is long in starting, as with a slow pull of its image,
// keeps neither the Telegram account nor a setup change waiting.
func TestStartTelegramBesideASlowStart(t *testing.T) {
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
	load, start := telegramLoad, startAssistant
	t.Cleanup(func() { telegramLoad, startAssistant = load, start })
	telegramLoad = func(context.Context, *store.DB) (setup.Data, error) {
		d := setup.Default()
		d.Telegram.Enabled = true
		return d, nil
	}
	var attempts atomic.Int32
	first := make(chan struct{})
	once := sync.OnceFunc(func() { close(first) })
	// Ends only as it is given up: by the change, then by the shutdown.
	startAssistant = func(ctx context.Context, _ setup.Data, _ assistant.Options) (*assistant.Assistant, error) {
		attempts.Add(1)
		once()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	var starts atomic.Int32
	bus := pubsub.New[changefeed.Change]()
	svc, lm, stop := startTelegram(t.Context(), secretAccess{}, telegramParts{DB: db, DataDir: t.TempDir(),
		Voice: &voice.Holder{}, Items: trace.Discard, Bus: bus, App: iosapp.New(iosapp.Config{DB: db, App: al, Flush: func() {}}),
		Log: slog.New(startsCounter{Handler: slog.DiscardHandler, n: &starts})})
	defer stop()
	<-first
	waitFor(t, "the account's start", func() bool { return starts.Load() == 1 })
	if !lm.Starting("me") {
		t.Fatal("the assistant is not starting any more")
	}
	if n := len(lm.Configured()); n != 1 || svc.Status().State != "not_configured" {
		t.Errorf("%d operators, telegram %s", n, svc.Status().State)
	}
	bus.Publish("setup", changefeed.Change{Type: setup.KindOperator, ID: "me"})
	waitFor(t, "the change taking the start over", func() bool { return attempts.Load() >= 2 })
}
