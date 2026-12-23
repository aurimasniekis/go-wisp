package iosapp_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/trace"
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
