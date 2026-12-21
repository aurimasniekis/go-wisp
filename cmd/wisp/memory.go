package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/llm/dreamer"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// dreamAuth returns the dreams' credential: the brain's, else zero (the
// local login).
func dreamAuth(lookup assistant.Lookup) func() settings.Auth {
	return func() settings.Auth {
		auth, _ := assistant.Credential(lookup)
		return auth
	}
}

// keepMemory starts each operator's dream when it is due (docs/memory.md,
// "Writing: the dreamer"), checking every minute until ctx ends. Dreams run
// one at a time.
func keepMemory(ctx context.Context, conn *store.DB, svc *memory.Service, l *slog.Logger) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		dreamDue(ctx, conn, svc, l)
	}
}

// dreamDue runs the dreams that are due now.
func dreamDue(ctx context.Context, conn *store.DB, svc *memory.Service, l *slog.Logger) {
	d, err := setup.FromResources(ctx, conn.Read())
	if err != nil || !d.Memory.Enabled {
		return
	}
	for _, op := range d.Operators {
		if ctx.Err() != nil {
			return
		}
		loc, err := op.Location()
		if err != nil {
			loc = time.UTC
		}
		due, err := svc.Due(ctx, op.ID, d.Memory, loc)
		if err != nil {
			l.Warn("memory: checking for a dream failed", "operator", op.ID, "err", err)
			continue
		}
		if !due {
			continue
		}
		if _, err := svc.Dream(ctx, op.ID, d.Memory); err != nil && !errors.Is(err, memory.ErrBusy) && !errors.Is(err, dreamer.ErrDreamOpen) {
			l.Warn("memory: the dream failed", "operator", op.ID, "err", err)
		}
	}
}
