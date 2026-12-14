package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/audit"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// keepConversations deletes conversations past the conversations settings'
// keep, with their items, their workers and the files sent as long ago,
// every hour until ctx ends.
func keepConversations(ctx context.Context, conn *store.DB, workers *worker.Manager, files *attachment.Store, log *auditlog.Log, l *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		pruneOnce(ctx, conn, workers, files, log, l, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pruneOnce prunes what is due at now.
func pruneOnce(ctx context.Context, conn *store.DB, workers *worker.Manager, files *attachment.Store, log *auditlog.Log, l *slog.Logger, now time.Time) {
	d, err := setup.FromResources(ctx, conn.Read())
	if err != nil || d.Conversations.Keep <= 0 {
		return
	}
	removed := 0
	if files != nil {
		if removed, err = files.Prune(now.Add(-d.Conversations.Keep)); err != nil {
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
	if total.Conversations == 0 && removed == 0 {
		return
	}
	l.Info("pruned conversations", "conversations", total.Conversations, "items", total.Items, "workers", forgot, "attachments", removed, "keep", d.Conversations.Keep)
	_ = log.Recorder().Record(ctx, audit.Event{Action: "conversations.prune", Actor: audit.Actor{Kind: audit.KindSystem, Name: "retention"},
		Target: audit.Target{Kind: "conversations"},
		Details: map[string]any{"conversations": total.Conversations, "items": total.Items, "workers": forgot, "attachments": removed,
			"keep": d.Conversations.Keep.String()}})
}
