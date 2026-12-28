package main

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestAppLogChecks(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t),
		Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now()
	l, err := applog.Open(t.Context(), db, applog.Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	checks := appLogChecks(l)
	for _, c := range checks {
		if err := c.Func(t.Context()); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
	}
	// A row written while the clock was an hour ahead.
	now = now.Add(time.Hour)
	if _, _, err := l.Accept(t.Context(), "me", applog.Send{ClientID: 1, Chat: applog.QuickChat, Text: "hello", Format: "plain"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-time.Hour)
	if err := checks[1].Func(t.Context()); err == nil || !strings.Contains(err.Error(), "operator me") {
		t.Errorf("%s: %v", checks[1].Name, err)
	}
	// The log's own handle has its own health.
	l.Durable().Health().Degrade("test")
	if err := checks[0].Func(t.Context()); err == nil || !strings.Contains(err.Error(), "test") {
		t.Errorf("%s: %v", checks[0].Name, err)
	}
	// It stops, and the log can be closed after.
	keepAppLog(t.Context(), l, nil)()
}
