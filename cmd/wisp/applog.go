package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/health"
	"github.com/aurimasniekis/go-x/sqlitedb"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// keepAppLog prunes the events of the iOS app's log, at once and then every
// hour, until ctx ends or the returned function is called. That one waits for
// a run under way, so the log can be closed after it.
func keepAppLog(ctx context.Context, l *applog.Log, log *slog.Logger) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if err := l.PruneEvents(ctx); err != nil && ctx.Err() == nil {
				log.Warn("pruning the app's events failed", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

// knownOperator says whether the setup has the operator.
func knownOperator(conn *store.DB) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, operator string) (bool, error) {
		_, err := config.Get(ctx, conn.Read(), setup.KindOperator, operator)
		if errors.Is(err, apperr.ErrNotFound) {
			return false, nil
		}
		return err == nil, err
	}
}

// appFilesCheck says when the store of the app's files is missing, and names
// the file that would say it is there (docs/deployment.md, "Backup").
func appFilesCheck(files *appfiles.Files) health.Check {
	return health.Check{Name: "app_log.files", Func: func(ctx context.Context) error {
		err := files.Present(ctx)
		switch {
		case errors.Is(err, appfiles.ErrMissing):
			return health.Degrade("files_missing", fmt.Errorf("the file store is missing: %s is not there", files.Marker()))
		case err != nil:
			return health.Degrade("unknown", err)
		}
		return nil
	}}
}

// followCheck says when what is said on Telegram and in the web chat doesn't
// reach the app's log. It comes later, once the log can be written again.
func followCheck(app *iosapp.Gateway) health.Check {
	return health.Check{Name: "app_log.other_channels", Func: func(context.Context) error {
		if err := app.FollowProblem(); err != nil {
			return health.Degrade("behind", fmt.Errorf("messages of other channels aren't shown in the iOS app for now: %w", err))
		}
		return nil
	}}
}

// sortCheck says when the model that sorts the app's talks has failed for the
// last ones.
func sortCheck(app *iosapp.Gateway) health.Check {
	return health.Check{Name: "app_log.talks", Func: func(context.Context) error {
		if err := app.SortProblem(); err != nil {
			return health.Degrade("unsorted", err)
		}
		return nil
	}}
}

// innerCheck says when inner rows were left out of the app's log for good.
func innerCheck(app *iosapp.Gateway) health.Check {
	return health.Check{Name: "app_log.inner", Func: func(context.Context) error {
		if err := app.InnerProblem(); err != nil {
			return health.Degrade("left_out", fmt.Errorf("some of the brain's work isn't shown in the iOS app: %w", err))
		}
		return nil
	}}
}

// appLogChecks are the health checks of the iOS app's log: its own handle on
// the database, which has its own health state, and rows ahead of the clock.
func appLogChecks(l *applog.Log) []health.Check {
	return []health.Check{
		{Name: "app_log.db", Func: func(ctx context.Context) error {
			// A full disk clears only when a probe can write again.
			h := l.Durable().Health()
			h.ProbeSpace(ctx)
			switch s := h.Status(); s.State {
			case sqlitedb.HealthOK:
				return l.Durable().Read().PingContext(ctx)
			case sqlitedb.HealthDegraded:
				return health.Degrade("degraded", errors.New(s.Reason))
			default:
				return health.Fail("failed", errors.New(s.Reason))
			}
		}},
		{Name: "app_log.clock", Func: func(ctx context.Context) error {
			ahead, err := l.Ahead(ctx)
			if err != nil {
				return health.Degrade("unknown", err)
			}
			if len(ahead) == 0 {
				return nil
			}
			var lines []string
			for _, o := range slices.Sorted(maps.Keys(ahead)) {
				lines = append(lines, fmt.Sprintf("operator %s: the newest row is dated %s", o, ahead[o].Format(time.RFC3339)))
			}
			return health.Degrade("ahead", fmt.Errorf("the clock was ahead once, new rows get that time until it has caught up: %s",
				strings.Join(lines, "; ")))
		}},
	}
}
