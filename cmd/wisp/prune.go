package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/audit"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// keepConversations deletes conversations past the conversations settings'
// keep, with their items, their workers and the files sent as long ago, and
// the iOS app's rows of that age with theirs, every hour until ctx ends. The
// app's unsent files are tidied on the same round, and what is left of deleted
// topics is removed, whatever keep says.
func keepConversations(ctx context.Context, conn *store.DB, workers *worker.Manager, files *attachment.Store, app *appfiles.Files, log *auditlog.Log, l *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		pruneOnce(ctx, conn, workers, files, app, log, l, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pruneOnce prunes what is due at now.
func pruneOnce(ctx context.Context, conn *store.DB, workers *worker.Manager, files *attachment.Store, app *appfiles.Files, log *auditlog.Log, l *slog.Logger, now time.Time) {
	if app != nil {
		if err := app.Tidy(ctx); err != nil && ctx.Err() == nil {
			l.Warn("tidying the app's files failed", "err", err)
		}
		// What a stop or an error left of deleted topics.
		if _, err := app.Purge(ctx); err != nil && ctx.Err() == nil {
			l.Warn("removing the messages of deleted topics failed", "err", err)
		}
	}
	d, err := setup.FromResources(ctx, conn.Read())
	if err != nil || d.Conversations.Keep <= 0 {
		return
	}
	rows := 0
	// The app's rows go first; attachments that its log still shows stay.
	var keep func(operator, id string) bool
	if app != nil {
		if rows, err = app.Remove(ctx, now.Add(-d.Conversations.Keep)); err != nil {
			l.Warn("pruning the app's log failed", "err", err)
		}
		keep = func(operator, id string) bool { return app.Keeps(ctx, operator, id) }
	}
	removed := 0
	if files != nil {
		if removed, err = files.Prune(now.Add(-d.Conversations.Keep), keep); err != nil {
			l.Warn("pruning attachments failed", "err", err)
		}
	}
	var total conversation.Pruned
	forgot := 0
	for {
		p, err := conversation.Prune(ctx, conn, now.Add(-d.Conversations.Keep))
		if err != nil {
			l.Warn("pruning conversations failed", "err", err)
			break
		}
		total.Conversations += p.Conversations
		total.Items += p.Items
		if workers != nil {
			n, err := workers.Forget(p.Threads)
			forgot += n
			if err != nil {
				l.Warn("deleting pruned workers failed", "err", err)
			}
		}
		if !p.Full() || ctx.Err() != nil {
			break
		}
	}
	if total.Conversations == 0 && removed == 0 && rows == 0 {
		return
	}
	l.Info("pruned conversations", "conversations", total.Conversations, "items", total.Items, "workers", forgot, "attachments", removed, "app_rows", rows, "keep", d.Conversations.Keep)
	_ = log.Recorder().Record(ctx, audit.Event{Action: "conversations.prune", Actor: audit.Actor{Kind: audit.KindSystem, Name: "retention"},
		Target: audit.Target{Kind: "conversations"},
		Details: map[string]any{"conversations": total.Conversations, "items": total.Items, "workers": forgot, "attachments": removed,
			"app_rows": rows, "keep": d.Conversations.Keep.String()}})
}
