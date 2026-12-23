package iosapp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// innerLog opens the log of a database that nothing runs over, with inner rows
// from from on.
func innerLog(t *testing.T, db *store.DB, from time.Time) {
	t.Helper()
	openLog(t, db)
	change(t, db, "UPDATE app_operators SET inner_from = ?, follow_from = ?", trace.NewID(from), trace.NewID(from))
}

// stillThere has the brain know the job as one that goes on.
func stillThere(t *testing.T, db *store.DB, thread string) {
	t.Helper()
	change(t, db, `INSERT INTO brain_sessions (operator, thread, state, started, updated, doc) VALUES ('me', ?, 'idle', 1, 1, '{}')`, thread)
}

// worked is an item of the brain's job j1.
func worked(at time.Time, typ string, data object) trace.Item {
	it := item(at, typ, "", "", data)
	it.Thread = "j1"
	return it
}

func tasked(at time.Time, source, re, text string, isNew bool) trace.Item {
	return worked(at, "front.block", object{"kind": "task", "re": re, "text": text, "new": isNew, "source": source})
}

// allRows are the operator's rows, inner ones too.
func (w *wisp) allRows(t *testing.T) []applog.Row {
	t.Helper()
	rows, _, err := w.app.AllHistory(t.Context(), "me", applog.QuickChat, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func innerOf(t *testing.T, r applog.Row) (in applog.Inner) {
	t.Helper()
	if err := json.Unmarshal([]byte(r.Inner), &in); err != nil {
		t.Fatalf("row %d: %v", r.ID, err)
	}
	return in
}

// story is each row in short, in their order.
func (w *wisp) story(t *testing.T) (out []string) {
	t.Helper()
	for _, r := range w.allRows(t) {
		s := r.Kind
		if r.Via != "" {
			s += " " + r.Via
		}
		if r.Kind != applog.KindMessage {
			switch in := innerOf(t, r); {
			case in.Note != nil && in.Note.Withdrawn:
				s += " withdrawn"
			case in.Tool != nil:
				s += " " + in.Tool.Name
			case in.Session != nil && r.Kind == applog.KindSessionStart:
				s += " " + strings.Join(append([]string{in.Session.State}, in.Session.WaitsFor...), " ")
			case in.Session != nil:
				s += fmt.Sprintf(" %s %d calls %d ms", in.Session.Outcome, *in.Session.Tools, *in.Session.ActiveMS)
			}
		}
		if r.Text != "" {
			s += ": " + r.Text
		}
		out = append(out, s)
	}
	return out
}

// tells waits until the log tells this, and a while for more.
func (w *wisp) tells(t *testing.T, want ...string) {
	t.Helper()
	ok := func() bool { return slices.Equal(w.story(t), want) }
	for end := time.Now().Add(10 * time.Second); !ok() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	time.Sleep(100 * time.Millisecond) // nothing more may come
	if !ok() {
		t.Fatalf("the log has\n%s\nwant\n%s", strings.Join(w.story(t), "\n"), strings.Join(want, "\n"))
	}
}

// aJob is a job as the Front and the brain write it, and what the log tells of
// it.
func aJob(at time.Time) (items []trace.Item, want []string) {
	n := 0
	next := func() time.Time { n++; return at.Add(time.Duration(n) * time.Millisecond) }
	call := func(name, output string, failed bool) trace.Item {
		return worked(next(), "brain.tool_call", object{"id": "c", "name": name, "input": object{"a": 1}, "output": output, "is_error": failed, "duration_ms": 12.5})
	}
	turnEnd := func(ms int) trace.Item {
		return worked(next(), "brain.turn_end", object{"result": object{"duration": time.Duration(ms) * time.Millisecond}})
	}
	note := func(id, text string) trace.Item {
		return worked(next(), "brain.note", object{"ID": id, "Kind": "tell", "Text": text})
	}
	items = []trace.Item{
		said(next(), "telegram_chat", "tg-1", "roses"),
		tasked(next(), "telegram_chat", "tg-1", "Find out.", true),
		worked(next(), "brain.session", object{"purpose": "Find out.", "origin": "front"}),
		worked(next(), "brain.wake", object{"origin": "front"}),
		worked(next(), "brain.turn", object{}),
		call("mcp__calendar__list", "[]", false),
		call("Bash", "no such file", true),
		note("n-1", "Late winter."),
		worked(next(), "brain.note", object{"id": "n-1", "kind": "tell", "text": "Late winter."}), // the Front's
		block(next(), "telegram_chat", "t2", "n-1", "In late winter."),
		note("n-2", "Too late."),
		turnEnd(1000),
		worked(next(), "brain.paused", object{"waits_for": []string{"worker", "timer"}}),
		worked(next(), "brain.wake", object{"origin": "schedule"}),
		worked(next(), "brain.turn", object{}),
		worked(next(), "brain.advice", object{"withdrawn": []string{"n-2"}}),
		turnEnd(500),
		worked(next(), "brain.end", object{"summary": "Told.", "turns": 2, "cost_usd": 0.5}),
		worked(next(), "brain.wake", object{"origin": "worker"}), // wakes no ended job
	}
	return items, []string{"message telegram: roses", "task telegram: Find out.", "session_start telegram ended: Find out.",
		"tool_call telegram list", "tool_call telegram Bash", "brain_reply telegram: Late winter.", "message telegram: In late winter.",
		"brain_reply telegram withdrawn: Too late.", "session_end telegram done 2 calls 1500 ms: Told."}
}

// TestInnerRows: a job's items give their rows, in the order of what happened
// and among the messages.
func TestInnerRows(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	insert(t, db, tasked(at.Add(-time.Hour), "telegram_chat", "tg-0", "from before", true))
	items, want := aJob(at)
	insert(t, db, items...)
	w := run(t, db, &model{}, options{})
	w.tells(t, want...)
	for _, r := range w.allRows(t) {
		if r.Kind == applog.KindMessage {
			continue
		}
		in := innerOf(t, r)
		if r.Job != "j1" || r.State != "" || r.Progress != "" || r.At.IsZero() {
			t.Errorf("%+v", r)
		}
		switch {
		case r.Kind == applog.KindTask:
			if r.From != applog.FromFront || r.ReplyTo != 1 || !in.Task.New {
				t.Errorf("task: %+v", r)
			}
		case r.Kind == applog.KindSessionEnd:
			if s := in.Session; *s.Turns != 2 || *s.CostUSD != 0.5 || s.StartedAt == "" || s.State != "" {
				t.Errorf("end: %s", r.Inner)
			}
		case r.Text == "" && in.Tool.Name == "list":
			if tool := in.Tool; tool.Server != "calendar" || string(tool.Input) != `{"a":1}` || *tool.DurationMS != 12 || tool.IsError || !tool.Output {
				t.Errorf("call: %s", r.Inner)
			}
		case r.Text == "" && in.Tool != nil:
			if tool := in.Tool; tool.Server != "" || !tool.IsError || tool.Error != "no such file" {
				t.Errorf("failed call: %s", r.Inner)
			}
		}
	}
	if rows := w.rows(t); len(rows) != 2 {
		t.Errorf("%d rows without inner ones", len(rows))
	}
	if s, err := w.app.Snapshot(t.Context(), "me", 1); err != nil || s.Chats[0].Unread != 0 {
		t.Errorf("snapshot: %+v, %v", s, err)
	}
}

// TestInnerRowsOnce: with a stop after each item, and each read again at every
// start, the rows and the totals are the same.
func TestInnerRowsOnce(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	stillThere(t, db, "j1")
	items, want := aJob(at)
	for i, it := range items {
		insert(t, db, it)
		if i%4 != 0 && i < len(items)-1 {
			continue
		}
		w := run(t, db, &model{}, options{})
		waitFor(t, "the items read through", func() bool { return w.files.CaughtUp("me") })
		w.stop(t)
	}
	run(t, db, &model{}, options{}).tells(t, want...)
}

// TestUnfinishedCall: a call that its turn cut says so, and has no duration.
func TestUnfinishedCall(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	insert(t, db, tasked(at, "telegram_chat", "tg-1", "Find out.", true),
		worked(at.Add(time.Millisecond), "brain.tool_call", object{"name": "Bash", "unfinished": true}))
	w := run(t, db, &model{}, options{})
	w.tells(t, "task telegram: Find out.", "tool_call telegram Bash")
	if tool := innerOf(t, w.allRows(t)[1]).Tool; !tool.Unfinished || tool.DurationMS != nil || tool.Output {
		t.Errorf("the call: %+v", tool)
	}
}

// TestInnerRowsReopened: a job that goes on after its end says so, and ends again
// with the totals of all of it.
func TestInnerRowsReopened(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	items, want := aJob(at)
	insert(t, db, items...)
	w := run(t, db, &model{}, options{})
	w.tells(t, want...)
	later := func(n int) time.Time { return at.Add(time.Second + time.Duration(n)*time.Millisecond) }
	insert(t, db, tasked(later(1), "ios_client", "app-1", "And the hedge?", false), worked(later(2), "brain.wake", object{"origin": "front"}))
	want[2] = "session_start telegram queued: Find out."
	want = append(want, "task telegram: And the hedge?")
	w.tells(t, want...)
	insert(t, db, worked(later(3), "brain.turn", object{}), worked(later(4), "brain.tool_call", object{"name": "Read"}),
		worked(later(5), "brain.turn_end", object{"result": object{"duration": time.Second}}),
		worked(later(6), "brain.end", object{"outcome": "failed", "turns": 3}))
	want[2] = "session_start telegram ended: Find out."
	w.tells(t, append(want, "tool_call telegram Read", "session_end telegram failed 3 calls 2500 ms")...)
}

// TestInnerRowsOfRoutines: a routine's job is known by its session. One of a
// program has no rows, nor has what is asked of it later.
func TestInnerRowsOfRoutines(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	stillThere(t, db, "r1")
	of := func(thread string, it trace.Item) trace.Item { it.Thread = thread; return it }
	insert(t, db,
		of("r1", worked(at, "brain.session", object{"purpose": "Every morning.", "origin": "routine"})),
		of("p1", tasked(at.Add(1*time.Millisecond), "api", "api-1", "A program's.", true)),
		of("p1", worked(at.Add(2*time.Millisecond), "brain.session", object{"purpose": "A program's.", "origin": "front"})),
		of("p1", worked(at.Add(3*time.Millisecond), "brain.tool_call", object{"name": "Bash"})),
		of("r1", worked(at.Add(4*time.Millisecond), "brain.restored", object{"state": "idle", "waits_for": []string{"event"}})))
	w := run(t, db, &model{}, options{})
	w.tells(t, "session_start waiting event: Every morning.")
	if in := innerOf(t, w.allRows(t)[0]); in.Session.Origin != "routine" {
		t.Errorf("origin %q", in.Session.Origin)
	}
}

// TestLateTask: a task that is written after its job's items still gives all the
// rows.
func TestLateTask(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	stillThere(t, db, "j1")
	w := run(t, db, &model{}, options{})
	items := []trace.Item{
		tasked(at, "telegram_chat", "tg-1", "Find out.", true),
		worked(at.Add(1*time.Millisecond), "brain.session", object{"purpose": "Find out.", "origin": "front"}),
		worked(at.Add(2*time.Millisecond), "brain.turn", object{}),
		worked(at.Add(3*time.Millisecond), "brain.tool_call", object{"name": "Bash"}),
	}
	insert(t, db, items[1:]...)
	insert(t, db, said(at.Add(4*time.Millisecond), "telegram_chat", "tg-2", "in time"))
	w.tells(t, "message telegram: in time")
	w.emit(t, items[0])
	w.tells(t, "message telegram: in time", "task telegram: Find out.", "session_start telegram working: Find out.", "tool_call telegram Bash")
}

// TestBrokenInnerRows: what can't be stored of the brain's work keeps no message
// back, is said on the Health page and isn't tried again.
func TestBrokenInnerRows(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	change(t, db, "CREATE TRIGGER refuse BEFORE INSERT ON app_messages WHEN NEW.kind = 'tool_call' BEGIN SELECT RAISE(ABORT, 'broken'); END")
	items, _ := aJob(at)
	insert(t, db, items...)
	w := run(t, db, &model{}, options{})
	w.tells(t, "message telegram: roses", "message telegram: In late winter.")
	if err := w.gw.InnerProblem(); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("the problem: %v", err)
	}
	if err := w.gw.FollowProblem(); err != nil {
		t.Errorf("the messages: %v", err)
	}
	w.stop(t)
	change(t, db, "DROP TRIGGER refuse")
	w = run(t, db, &model{}, options{})
	w.tells(t, "message telegram: roses", "message telegram: In late winter.")
	if err := w.gw.InnerProblem(); err != nil {
		t.Errorf("after a restart: %v", err)
	}
}

// TestSessionsAtAStart: a session whose end was never written is ended by the
// next start, once, with what the brain stored of it. One that goes on isn't.
func TestSessionsAtAStart(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ state, want string }{
		"done":   {"done", "session_end telegram  1 calls 0 ms: Told."},
		"failed": {"failed", "session_end telegram  1 calls 0 ms: Told."},
		"gone":   {"", "session_end telegram  1 calls 0 ms"},
		"idle":   {"idle", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			at := time.Now().Add(-time.Second)
			innerLog(t, db, at.Add(-time.Minute))
			insert(t, db, tasked(at, "telegram_chat", "tg-1", "Find out.", true),
				worked(at.Add(1*time.Millisecond), "brain.session", object{"purpose": "Find out.", "origin": "front"}),
				worked(at.Add(2*time.Millisecond), "brain.turn", object{}),
				worked(at.Add(3*time.Millisecond), "brain.tool_call", object{"name": "Bash"}))
			if tt.state != "" {
				change(t, db, `INSERT INTO brain_sessions (operator, thread, state, started, updated, doc) VALUES ('me', 'j1', ?, 1, 1, '{"summary":"Told.","turns":3}')`, tt.state)
			}
			want := []string{"task telegram: Find out.", "session_start telegram working: Find out.", "tool_call telegram Bash"}
			if tt.want != "" {
				want[1] = "session_start telegram ended: Find out."
				want = append(want, tt.want)
			}
			for range 2 {
				w := run(t, db, &model{}, options{})
				w.tells(t, want...)
				w.stop(t)
			}
		})
	}
}

// TestNoteAfterItsCalls: the app's answer to a note comes after the rows of what
// led to it, and isn't held up for long when those can't be read.
func TestNoteAfterItsCalls(t *testing.T) {
	t.Parallel()
	calls := func(w *wisp) *jobBrain {
		return &jobBrain{fn: func(_ int, _ string, call callTool) {
			for i := range 3 {
				it := worked(time.Now(), "brain.tool_call", object{"name": fmt.Sprintf("Tool%d", i)})
				if b := w.lm.Brains(); len(b) > 0 && len(b[0].Sessions) > 0 {
					it.Thread = b[0].Sessions[0].Thread
				}
				w.gw.Items(w.items).Emit(it)
			}
			tell(call, "Done.")
		}}
	}
	db := seeded(t)
	engine := &jobBrain{}
	w := run(t, db, passing(), options{brain: engine})
	engine.fn = calls(w).fn
	w.opened(t)
	if err := w.app.BeginInner(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	w.send(t, 1, "new job", 0)
	waitFor(t, "the answer", func() bool { return len(w.told(t)) == 1 })
	var kinds []string
	for _, r := range w.allRows(t) {
		kinds = append(kinds, r.Kind)
	}
	last := slices.Index(kinds[1:], applog.KindMessage) + 1
	n := 0
	for _, k := range kinds[:last] {
		if k == applog.KindToolCall {
			n++
		}
	}
	if n != 3 || !slices.Contains(kinds[:last], applog.KindBrainReply) || !slices.Contains(kinds[:last], applog.KindTask) {
		t.Errorf("before the answer: %v", kinds)
	}
}

// TestToolCallDetails: they are of the operator's own calls, masked, and longer
// than the row.
func TestToolCallDetails(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	at := time.Now()
	innerLog(t, db, at.Add(-time.Minute))
	long := strings.Repeat("x", 10_000)
	insert(t, db, tasked(at, "telegram_chat", "tg-1", "Find out.", true),
		worked(at.Add(time.Millisecond), "brain.tool_call", object{"name": "Bash", "input": object{"command": long, "password": "hunter2x"},
			"output": "token=hunter2x " + long, "is_error": true}))
	w := run(t, db, &model{}, options{})
	w.tells(t, "task telegram: Find out.", "tool_call telegram Bash")
	call := w.allRows(t)[1]
	in := innerOf(t, call)
	if !in.Tool.InputCut || !in.Tool.ErrorCut || strings.Contains(call.Inner, "hunter2x") || len(in.Tool.Input) > 4096 {
		t.Errorf("the row: %s", call.Inner)
	}
	d, err := w.gw.ToolCall(t.Context(), "me", call.ID)
	if err != nil || d.InputCut || d.OutputCut || !strings.Contains(string(d.Input), long) || d.Output != "token=[REDACTED] "+long ||
		strings.Contains(string(d.Input), "hunter2x") {
		t.Errorf("details: %+v, %v", d, err)
	}
	for _, tt := range []struct {
		operator string
		id       int64
	}{{"you", call.ID}, {"me", call.ID - 1}, {"me", 999}} {
		if _, err := w.gw.ToolCall(t.Context(), tt.operator, tt.id); !errors.Is(err, iosapp.ErrCallUnknown) {
			t.Errorf("%s, row %d: %v", tt.operator, tt.id, err)
		}
	}
	change(t, db, "DELETE FROM items WHERE type = 'brain.tool_call'")
	if _, err := w.gw.ToolCall(t.Context(), "me", call.ID); !errors.Is(err, iosapp.ErrOutputGone) {
		t.Errorf("without its item: %v", err)
	}
}
