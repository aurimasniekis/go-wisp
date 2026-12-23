package iosapp_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// workerEvent is a brain.worker item of the job j1's worker w-1.
func workerEvent(at time.Time, event string, data object) trace.Item {
	d := object{"event": event, "worker": "w-1", "turn": 1}
	for k, v := range data {
		d[k] = v
	}
	return worked(at, "brain.worker", d)
}

// workerRows are the operator's worker rows.
func (w *wisp) workerRows(t *testing.T) (out []applog.InnerWorker) {
	t.Helper()
	for _, r := range w.allRows(t) {
		if r.Kind == applog.KindWorker {
			out = append(out, *innerOf(t, r).Worker)
		}
	}
	return out
}

// workerIs waits until the one worker row is as ok says.
func (w *wisp) workerIs(t *testing.T, what string, ok func(applog.InnerWorker) bool) applog.InnerWorker {
	t.Helper()
	var rows []applog.InnerWorker
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if rows = w.workerRows(t); len(rows) == 1 && ok(rows[0]) {
			return rows[0]
		}
	}
	t.Fatalf("%s: %+v", what, rows)
	return applog.InnerWorker{}
}

// TestWorkerStates: one row per worker, in the state its items say.
func TestWorkerStates(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	stillThere(t, db, "j1")
	w := run(t, db, &model{}, options{})
	// The items are of this run: the start compares only those from before.
	next := time.Now
	step := func(event string, data object, state, waits, wants string, taken bool) applog.InnerWorker {
		t.Helper()
		insert(t, db, workerEvent(next(), event, data))
		return w.workerIs(t, event, func(r applog.InnerWorker) bool {
			return r.State == state && r.WaitsFor == waits && r.Wants == wants && r.TakenOver == taken
		})
	}
	insert(t, db, tasked(next(), "telegram_chat", "tg-1", "Plant.", true))
	step("started", object{"goal": "Plant token=hunter2x " + strings.Repeat("g", 3000)}, "running", "", "", false)
	step("turn", nil, "waiting", "brain", "", false)
	step("working", nil, "running", "", "", false)
	step("report", object{"report": "question", "text": "Which? password=hunter2x"}, "waiting", "answer", "Which? password=[REDACTED]", false)
	// A turn that ends after a question doesn't change what it waits for.
	step("turn", nil, "waiting", "answer", "Which? password=[REDACTED]", false)
	step("blocked", object{"blocked_on": "auth"}, "waiting", "sign_in", "", false)
	step("blocked", object{"blocked_on": "question"}, "waiting", "dialog", "", false)
	perm := func(s ...string) object {
		var out []object
		for _, summary := range s {
			out = append(out, object{"id": "p", "summary": summary})
		}
		return object{"pending": out}
	}
	step("permission", perm("Bash: ls", "Bash: rm"), "waiting", "permission", "Bash: ls", false)
	// The second one shows once the first is decided.
	step("decided", perm("Bash: rm"), "waiting", "permission", "Bash: rm", false)
	// A summary that was cut may end in half a secret.
	r := step("permission", perm("Bash: curl -H ghp_0123456789abcdef…"), "waiting", "permission", "Bash: curl -H …", false)
	if !r.WantsCut {
		t.Errorf("%+v", r)
	}
	step("decided", nil, "running", "", "", false)
	step("takeover", nil, "running", "", "", true)
	step("handback", nil, "running", "", "", false)
	step("takeover", nil, "running", "", "", true)
	step("report", object{"report": "result", "text": "Done."}, "running", "", "", true)
	r = step("finished", object{"reason": "stopped"}, "finished", "", "", false)
	if !r.GoalCut || len([]rune(r.Goal)) > 2000 || !strings.HasPrefix(r.Goal, "Plant token=hunter2x ") || r.Report != "Done." || r.EndedAt == "" || r.StartedAt == "" { // a goal isn't masked
		t.Errorf("%+v", r)
	}
	// Nothing changes a worker that is over.
	insert(t, db, workerEvent(next(), "working", nil), workerEvent(next(), "report", object{"report": "progress", "text": "Still."}))
	w.workerIs(t, "late", func(r applog.InnerWorker) bool { return r.Report == "Still." && r.State == "finished" })
	if got := len(w.workerRows(t)); got != 1 {
		t.Errorf("%d rows", got)
	}
}

// TestWorkerEnd: how a worker without a result ends.
func TestWorkerEnd(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		data object
		want string
	}{
		"stopped": {object{"reason": "stopped"}, "stopped"},
		"exit 0":  {object{"reason": "exited", "exit_code": 0}, "finished"},
		"exit 1":  {object{"reason": "exited", "exit_code": 1}, "failed"},
		"lost":    {object{"reason": "lost"}, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			at := time.Now()
			innerLog(t, db, at.Add(-time.Minute))
			stillThere(t, db, "j1")
			insert(t, db, tasked(at, "telegram_chat", "tg-1", "Plant.", true),
				workerEvent(at.Add(time.Millisecond), "started", nil), workerEvent(at.Add(2*time.Millisecond), "finished", tt.data))
			w := run(t, db, &model{}, options{})
			w.workerIs(t, name, func(r applog.InnerWorker) bool { return r.State == tt.want })
		})
	}
}

// TestWorkersAtAStart: no worker outlives the wisp that started it, and a start
// ends the rows that say otherwise, once. Items from before workers were told
// give none.
func TestWorkersAtAStart(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		result bool
		want   string
	}{
		"without a result": {false, "stopped"},
		"with one":         {true, "finished"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			at := time.Now().Add(-time.Second)
			innerLog(t, db, at.Add(-time.Minute))
			stillThere(t, db, "j1")
			insert(t, db, tasked(at, "telegram_chat", "tg-1", "Plant.", true))
			w := run(t, db, &model{}, options{})
			insert(t, db, workerEvent(time.Now(), "started", nil))
			if tt.result {
				insert(t, db, workerEvent(time.Now(), "report", object{"report": "result", "text": "Done."}))
			}
			insert(t, db, workerEvent(time.Now(), "permission", object{"pending": []object{{"summary": "Bash"}}}))
			w.workerIs(t, "followed", func(r applog.InnerWorker) bool { return r.State == "waiting" })
			w.stop(t)
			var ended string
			for i := range 2 {
				w = run(t, db, &model{}, options{})
				r := w.workerIs(t, "ended", func(r applog.InnerWorker) bool { return r.State == tt.want })
				if r.WaitsFor != "" || r.Wants != "" || r.EndedAt == "" || i > 0 && r.EndedAt != ended {
					t.Errorf("%+v", r)
				}
				ended = r.EndedAt
				w.stop(t)
			}
		})
	}
	t.Run("before", func(t *testing.T) {
		t.Parallel()
		db := seeded(t)
		at := time.Now()
		innerLog(t, db, at.Add(-time.Minute))
		change(t, db, "UPDATE app_operators SET workers_from = ?", trace.NewID(at))
		old := workerEvent(at.Add(-time.Second), "started", nil)
		old.Data = object{"event": "started", "worker": "w-0"}
		insert(t, db, tasked(at.Add(-2*time.Second), "telegram_chat", "tg-1", "Plant.", true), old,
			workerEvent(at.Add(time.Millisecond), "started", nil))
		w := run(t, db, &model{}, options{})
		w.workerIs(t, "the new one alone", func(r applog.InnerWorker) bool { return r.ID == "w-1" })
	})
}

// TestSessionWorkers: the end of a session counts its workers.
func TestSessionWorkers(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	stillThere(t, db, "j1")
	insert(t, db, tasked(at, "telegram_chat", "tg-1", "Plant.", true),
		worked(at.Add(1*time.Millisecond), "brain.session", object{"purpose": "Plant.", "origin": "front"}),
		workerEvent(at.Add(2*time.Millisecond), "started", nil),
		worked(at.Add(3*time.Millisecond), "brain.end", object{"summary": "Told.", "turns": 1}))
	w := run(t, db, &model{}, options{})
	w.tells(t, "task telegram: Plant.", "session_start telegram ended: Plant.", "worker telegram",
		"session_end telegram done 0 calls 0 ms: Told.")
	for _, r := range w.allRows(t) {
		if in := innerOf(t, r); r.Kind == applog.KindSessionEnd && (in.Session.Workers == nil || *in.Session.Workers != 1) {
			t.Errorf("%s", r.Inner)
		}
	}
}

// workersByID are the operator's worker rows, by their worker.
func (w *wisp) workersByID(t *testing.T) map[string]applog.Row {
	t.Helper()
	out := map[string]applog.Row{}
	for _, r := range w.allRows(t) {
		if r.Kind == applog.KindWorker {
			out[innerOf(t, r).Worker.ID] = r
		}
	}
	return out
}

// TestWorkersOfARestoredSession: the workers that a restored session had run no
// more, and their rows say so, whichever comes first, that or their end. A row
// that is over stays as it is, and a worker started since is not touched.
func TestWorkersOfARestoredSession(t *testing.T) {
	t.Parallel()
	started := func(at time.Time) trace.Item { return workerEvent(at, "started", nil) }
	restored := func(at time.Time) trace.Item {
		return worked(at, "brain.restored", object{"state": "idle", "workers": []string{"w-1"}})
	}
	finished := func(at time.Time) trace.Item {
		return workerEvent(at, "finished", object{"reason": "exited", "exit_code": 1})
	}
	result := func(at time.Time) trace.Item {
		return workerEvent(at, "report", object{"report": "result", "text": "Done."})
	}
	for name, tt := range map[string]struct {
		items []func(time.Time) trace.Item
		want  string
	}{
		"without a result":  {[]func(time.Time) trace.Item{started, restored}, "stopped"},
		"with one":          {[]func(time.Time) trace.Item{started, result, restored}, "finished"},
		"its end before it": {[]func(time.Time) trace.Item{started, finished, restored}, "failed"},
		"its end after it":  {[]func(time.Time) trace.Item{started, restored, finished}, "stopped"},
		"working after it": {[]func(time.Time) trace.Item{started, restored,
			func(at time.Time) trace.Item { return workerEvent(at, "working", nil) }}, "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			innerLog(t, db, time.Now().Add(-time.Minute))
			stillThere(t, db, "j1")
			w := run(t, db, &model{}, options{})
			insert(t, db, tasked(time.Now(), "telegram_chat", "tg-1", "Plant.", true))
			var rev int64
			for _, item := range tt.items {
				insert(t, db, item(time.Now()))
				time.Sleep(2 * time.Millisecond)
			}
			// The one a new supervisor starts, which also tells that all of
			// the above is read.
			insert(t, db, workerEvent(time.Now(), "started", object{"worker": "w-2"}))
			var rows map[string]applog.Row
			waitFor(t, "the second worker", func() bool { rows = w.workersByID(t); return len(rows) == 2 })
			if got := innerOf(t, rows["w-1"]).Worker; got.State != tt.want || got.EndedAt == "" {
				t.Errorf("w-1: %+v", got)
			}
			if got := innerOf(t, rows["w-2"]).Worker; got.State != applog.WorkerRunning {
				t.Errorf("w-2: %+v", got)
			}
			// Told again, and after a restart, it changes nothing.
			rev = rows["w-1"].Rev
			w.stop(t)
			w = run(t, db, &model{}, options{})
			insert(t, db, restored(time.Now()), finished(time.Now()),
				workerEvent(time.Now(), "started", object{"worker": "w-3"}))
			waitFor(t, "the third worker", func() bool { return len(w.workersByID(t)) == 3 })
			if got := w.workersByID(t)["w-1"]; got.Rev != rev {
				t.Errorf("w-1 changed again: %s", got.Inner)
			}
		})
	}
}

// manager says of a worker when it ended, if it did.
type manager struct{ ended atomic.Pointer[time.Time] }

func (m *manager) Get(id string) (worker.Info, error) {
	return worker.Info{ID: id, Ended: m.ended.Load()}, nil
}

// TestLostWorkers: the row of a worker whose end no item told is ended while
// wisp runs, once the manager has had it over for a while.
func TestLostWorkers(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	innerLog(t, db, time.Now().Add(-time.Minute))
	stillThere(t, db, "j1")
	m := &manager{}
	w := run(t, db, &model{}, options{manager: m, lost: 100 * time.Millisecond})
	insert(t, db, tasked(time.Now(), "telegram_chat", "tg-1", "Plant.", true), workerEvent(time.Now(), "started", nil))
	w.workerIs(t, "running", func(r applog.InnerWorker) bool { return r.State == applog.WorkerRunning })
	// One that only ends in an hour, as the manager's clock has it, is left
	// for its item.
	later := time.Now().Add(time.Hour)
	m.ended.Store(&later)
	time.Sleep(300 * time.Millisecond)
	w.workerIs(t, "not over for long enough", func(r applog.InnerWorker) bool { return r.State == applog.WorkerRunning })
	ended := time.Now().Add(-time.Second)
	m.ended.Store(&ended)
	w.workerIs(t, "stopped", func(r applog.InnerWorker) bool { return r.State == applog.WorkerStopped && r.EndedAt != "" })
}

// TestSetupChangeEndsWorkers: a setup change replaces the assistant, whose
// brain stops the workers when nothing hears of their end any more.
func TestSetupChangeEndsWorkers(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	innerLog(t, db, time.Now().Add(-time.Minute))
	f := &workers{}
	w := run(t, db, passing(), options{brain: allows(f), workers: f})
	w.send(t, 1, "new deploy", 0)
	w.heard(t, []string{"Started."}, nil)
	w.workerIs(t, "running", func(r applog.InnerWorker) bool { return r.State == applog.WorkerRunning })
	w.lm.Changed(t.Context())
	w.workerIs(t, "stopped", func(r applog.InnerWorker) bool { return r.State == applog.WorkerStopped && r.EndedAt != "" })
}
