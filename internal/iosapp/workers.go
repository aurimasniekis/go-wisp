package iosapp

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// Worker rows (docs/ios-app.md, "Workers"): one per worker, made where it was
// started and rewritten as it goes on, of the brain.worker items.

const (
	// maxGoal is the longest goal and report of a worker, and maxWants the
	// longest of what it asks, in code points.
	maxGoal  = 2000
	maxWants = 300
)

// Workers tells what is known of a worker. *worker.Manager is one.
type Workers interface {
	Get(id string) (worker.Info, error)
}

// workerItem is what the follower reads of a brain.worker item.
type workerItem struct {
	Event     string `json:"event"`
	Worker    string `json:"worker"`
	Turn      uint64 `json:"turn"`
	Goal      string `json:"goal"`
	BlockedOn string `json:"blocked_on"`
	Reason    string `json:"reason"`
	ExitCode  *int   `json:"exit_code"`
	Report    string `json:"report"`
	Text      string `json:"text"`
	Pending   []struct {
		Summary string `json:"summary"`
	} `json:"pending"`
}

// worker makes a worker's row, or changes it. Only the started item makes one:
// what comes before it, as when it is written late, is looked at again.
func (f *follower) worker(it entry) (func(*applog.Tx) (bool, error), error) {
	var w workerItem
	if err := it.read(&w); err != nil || w.Worker == "" {
		return nil, err
	}
	return func(tx *applog.Tx) (bool, error) {
		th, err := tx.Thread(it.thread)
		if errors.Is(err, applog.ErrNoRow) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		by := applog.Stamp(it.ts, it.id)
		id, err := tx.InnerByRef(applog.KindWorker, w.Worker)
		switch {
		case errors.Is(err, applog.ErrNoRow):
			if w.Event != worker.EventStarted {
				return false, nil
			}
			r, err := innerRow(tx, th, it, applog.KindWorker, applog.FromBrain)
			if err != nil {
				return false, err
			}
			r.Ref, r.ChangedBy = w.Worker, by
			row := &applog.InnerWorker{ID: w.Worker, State: applog.WorkerRunning, Turns: w.Turn, StartedAt: stamp(it.ts)}
			row.Goal, row.GoalCut = short(w.Goal, maxGoal)
			if _, err := tx.InsertInner(r, applog.Inner{Worker: row}); err != nil {
				return false, err
			}
			th.Workers++
			return true, nil
		case err != nil:
			return false, err
		}
		_, err = tx.ChangeInner(id, by, func(in *applog.Inner) bool {
			if in.Worker == nil {
				return false
			}
			apply(in, w, it.ts)
			return true
		})
		return true, err
	}, nil
}

// apply changes a worker's row as an item says ("What sets a state").
func apply(in *applog.Inner, w workerItem, at time.Time) {
	row := in.Worker
	row.Turns = w.Turn
	switch {
	case w.Event == worker.EventReport && (w.Report == worker.ReportResult || w.Report == worker.ReportProgress):
		row.Report, row.ReportCut = short(w.Text, maxGoal)
		in.Result = in.Result || w.Report == worker.ReportResult
	case w.Event == worker.EventTakeover:
		row.TakenOver = true
	case w.Event == worker.EventHandback:
		row.TakenOver = false
	}
	if row.Over() {
		row.TakenOver = false
		return
	}
	set := func(state, waits string) {
		row.State, row.WaitsFor, row.Wants, row.WantsCut = state, waits, "", false
	}
	switch {
	case w.Event == worker.EventFinished:
		state := applog.WorkerFailed
		switch {
		case in.Result:
			state = applog.WorkerFinished
		case w.Reason == "stopped":
			state = applog.WorkerStopped
		case w.ExitCode != nil && *w.ExitCode == 0:
			state = applog.WorkerFinished
		}
		set(state, "")
		row.TakenOver, row.EndedAt = false, stamp(at)
	case len(w.Pending) > 0:
		set(applog.WorkerWaiting, applog.WaitsPermission)
		row.Wants, row.WantsCut = wantsOf(w.Pending[0].Summary)
	case w.Event == worker.EventStarted || w.Event == worker.EventWorking || w.Event == worker.EventDecided:
		set(applog.WorkerRunning, "")
	case w.Event == worker.EventReport && w.Report == worker.ReportQuestion:
		set(applog.WorkerWaiting, applog.WaitsAnswer)
		row.Wants, row.WantsCut = short(maskText(w.Text), maxWants)
	case w.Event == worker.EventTurn:
		if row.WaitsFor != applog.WaitsAnswer {
			set(applog.WorkerWaiting, applog.WaitsBrain)
		}
		row.State = applog.WorkerWaiting
	case w.Event == worker.EventBlocked:
		waits := applog.WaitsDialog
		if w.BlockedOn == "auth" {
			waits = applog.WaitsSignIn
		}
		set(applog.WorkerWaiting, waits)
	}
}

// wantsOf is a permission's summary as the app gets it. One that was cut may
// end in half a secret.
func wantsOf(summary string) (string, bool) {
	cut := strings.HasSuffix(summary, ellipsis)
	if cut {
		summary = maskCut(summary)
	} else {
		summary = maskText(summary)
	}
	out, shortened := short(summary, maxWants)
	return out, cut || shortened
}

// goneWorker is a worker that runs no more, although no item said so, and when
// it ended.
type goneWorker struct {
	id    string
	ended time.Time
}

// gone says when each of the workers ended: at, when the manager can't say.
func (f *follower) gone(ids []string, at time.Time) []goneWorker {
	var out []goneWorker
	for _, id := range ids {
		g := goneWorker{id, at}
		if f.g.cfg.Workers != nil {
			if info, err := f.g.cfg.Workers.Get(id); err == nil && info.Ended != nil {
				g.ended = *info.Ended
			}
		}
		out = append(out, g)
	}
	return out
}

// endWorkers ends the rows of workers that are gone, as a start does: one that
// is over already stays as it is, and one without a row has none.
func endWorkers(tx *applog.Tx, gone []goneWorker) error {
	for _, g := range gone {
		id, err := tx.InnerByRef(applog.KindWorker, g.id)
		if errors.Is(err, applog.ErrNoRow) {
			continue
		}
		if err != nil {
			return err
		}
		if err := endWorker(tx, id, "", g.ended); err != nil {
			return err
		}
	}
	return nil
}

// endWorker ends the row of a worker that no item will end: finished with a
// result, else stopped. A row that is over doesn't change. by is as in
// applog.Tx.ChangeInner.
func endWorker(tx *applog.Tx, row int64, by string, ended time.Time) error {
	_, err := tx.ChangeInner(row, by, func(in *applog.Inner) bool {
		w := in.Worker
		if w == nil || w.Over() {
			return false
		}
		w.State = applog.WorkerStopped
		if in.Result {
			w.State = applog.WorkerFinished
		}
		w.WaitsFor, w.Wants, w.WantsCut, w.TakenOver, w.EndedAt = "", "", false, false, stamp(ended)
		return true
	})
	return err
}

// endLostWorkers ends the open rows of workers that are over although no item
// said so, as when a setup change came between a worker's end and its item. One
// that ended only now is left for that item.
func (f *follower) endLostWorkers(ctx context.Context, operator string) error {
	if f.g.cfg.Workers == nil {
		return nil
	}
	now := time.Now()
	open, err := f.g.cfg.App.OpenWorkers(ctx, operator, applog.Stamp(now, ""))
	if err != nil {
		return err
	}
	for _, row := range open {
		ended := now
		info, err := f.g.cfg.Workers.Get(row.Ref)
		switch {
		case errors.Is(err, worker.ErrNotFound):
		case err != nil || info.Ended == nil || now.Sub(*info.Ended) < f.g.cfg.LostWorkers:
			continue
		default:
			ended = *info.Ended
		}
		if err := f.g.cfg.App.Write(ctx, operator, func(tx *applog.Tx) error {
			return endWorker(tx, row.ID, applog.Stamp(now, ""), ended)
		}); err != nil {
			return err
		}
	}
	return nil
}

// compareWorkers ends the rows of the workers of earlier runs: no worker
// outlives the wisp that started it.
func (f *follower) compareWorkers(ctx context.Context, operator string) error {
	open, err := f.g.cfg.App.OpenWorkers(ctx, operator, f.start.at)
	if err != nil {
		return err
	}
	for _, row := range open {
		now := time.Now()
		ended := f.gone([]string{row.Ref}, now)[0].ended
		if err := f.g.cfg.App.Write(ctx, operator, func(tx *applog.Tx) error {
			return endWorker(tx, row.ID, applog.Stamp(now, ""), ended)
		}); err != nil {
			return err
		}
	}
	return nil
}
