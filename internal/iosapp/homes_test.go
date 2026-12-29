package iosapp_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

type callTool = func(tool string, args map[string]any) string

// jobBrain runs fn for each turn of a job; n counts the job's turns from 1.
type jobBrain struct {
	fn    func(n int, env string, call callTool)
	mu    sync.Mutex
	n     map[string]int
	turns atomic.Int32
}

func (b *jobBrain) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	if spec.Servers["brain"] == nil {
		return idleBrain{}, nil // the advisor
	}
	ct, st := mcp.NewInMemoryTransports()
	if _, err := spec.Servers["brain"].Connect(ctx, st, nil); err != nil {
		return nil, err
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fake", Version: "v0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	return job{b, cs, spec.Thread}, nil
}

type job struct {
	b      *jobBrain
	cs     *mcp.ClientSession
	thread string
}

func (j job) Turn(ctx context.Context, env string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	j.b.turns.Add(1)
	j.b.mu.Lock()
	if j.b.n == nil {
		j.b.n = map[string]int{}
	}
	j.b.n[j.thread]++
	n := j.b.n[j.thread]
	j.b.mu.Unlock()
	j.b.fn(n, env, func(tool string, args map[string]any) string {
		r, err := j.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return "ERROR: " + err.Error()
		}
		return r.Content[0].(*mcp.TextContent).Text
	})
	return brain.TurnResult{SessionID: "b1", Model: "test"}, ctx.Err()
}

func (j job) Close() error { return j.cs.Close() }

func tell(call callTool, text string) { call("note", map[string]any{"kind": "tell", "text": text}) }

// tells is a brain whose jobs tell text in each turn.
func tells(text string) *jobBrain {
	return &jobBrain{fn: func(_ int, _ string, call callTool) { tell(call, text) }}
}

var fullNote = regexp.MustCompile(`<note id="(n\d+)"[^>]*>([^<]*)</note>`)

// passing is a Front model that hands each message to the brain, a new job for
// "new …" and the first job otherwise, and passes notes on to Telegram's chat,
// which is where its operator is told news. Its session has to have heard of the
// first job: a new one, as after a restart, does only from a note or a chat's jobs.
func passing() *model {
	m := &model{}
	m.say = func(id, text string) string {
		thread := ` thread="t1"`
		if strings.HasPrefix(text, "new ") {
			thread = ""
		} else if env := m.sent(); !strings.Contains(env, `thread="t1"`) && !strings.Contains(env, ` jobs="t1`) {
			return fmt.Sprintf(`<none re=%q why="no job to hand it to"/>`, id)
		}
		return fmt.Sprintf(`<none re=%[1]q why="handed over"/><task re=%[1]q%[2]s>%[3]s</task>`, id, thread, text)
	}
	m.noteText = func(id, text string) string {
		// The Front may not copy a long note.
		text, _, _ = strings.Cut(strings.TrimPrefix(text, "This question is "), "\n")
		return fmt.Sprintf(`<send to="telegram_chat" re=%q>%s</send>`, id, text)
	}
	return m
}

// on is the operator saying something on another channel.
func (w *wisp) on(t *testing.T, source, id, text, reply string) {
	t.Helper()
	if err := w.lm.Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.lm.Message(context.Background(), "me", front.Msg{ID: id, Source: source, Text: text, At: time.Now(), ReplyTo: reply}); err != nil {
		t.Fatal(err)
	}
}

func (w *wisp) count(t *testing.T, db *store.DB, where string) int {
	t.Helper()
	w.items.Flush()
	return count(t, db, where)
}

// heard waits until told and Telegram have what is wanted, and a while for more.
func (w *wisp) heard(t *testing.T, app, telegram []string) {
	t.Helper()
	ok := func() bool { return slices.Equal(w.told(t), app) && slices.Equal(w.tg.sent(), telegram) }
	for end := time.Now().Add(10 * time.Second); !ok() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	time.Sleep(100 * time.Millisecond) // nothing more may come
	if !ok() {
		t.Fatalf("the app was told %q, Telegram %q; want %q and %q", w.told(t), w.tg.sent(), app, telegram)
	}
}

func (w *wisp) jobDone(t *testing.T) {
	t.Helper()
	waitFor(t, "end of the job's turn", func() bool {
		s := w.sessions()
		return len(s) > 0 && !slices.ContainsFunc(s, func(s brain.SessionView) bool { return s.State != brain.StateDone })
	})
	time.Sleep(50 * time.Millisecond) // it is saved
}

func change(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// TestJobAnswersInTheApp: the Front sends a job's news to Telegram, and it comes
// to the app, where the job was asked, as an answer to that message. Killed at
// any step of the way, it comes once after a restart.
func TestJobAnswersInTheApp(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	dir := t.TempDir()
	copies := map[string]string{}
	var w *wisp
	kill := func(step string) {
		if copies[step] != "" {
			return
		}
		w.items.Flush()
		path := filepath.Join(dir, strings.ReplaceAll(step, " ", "-")+".db")
		if err := db.Snapshot(context.Background(), path); err != nil {
			t.Error(err)
		}
		copies[step] = path
	}
	m := passing()
	pass := m.noteText
	m.noteText = func(id, text string) string {
		w.jobDone(t)
		kill("the note given")
		return pass(id, text)
	}
	w = run(t, db, m, options{brain: tells("News."), at: kill})
	sent := w.send(t, 1, "new job", 0)
	w.heard(t, []string{"News."}, nil)
	w.stop(t)

	for step, prepare := range map[string]string{"the note given": "", "before delivery 1": "", "after delivery 1": "",
		"three hours later": "UPDATE items SET ts = ts - 3 * 3600000"} {
		t.Run(step, func(t *testing.T) {
			path := copies[step]
			if prepare != "" {
				path = copies["the note given"]
			}
			if path == "" {
				t.Fatal("this step never came")
			}
			db := openDB(t, path)
			if prepare != "" {
				change(t, db, prepare)
			}
			for range 2 {
				b := tells("Again.")
				w := run(t, db, passing(), options{brain: b})
				w.heard(t, []string{"News."}, nil)
				if r := w.rows(t)[1]; r.ReplyTo != sent.ID {
					t.Errorf("it answers row %d", r.ReplyTo)
				}
				if n := b.turns.Load(); n != 0 {
					t.Errorf("%d turns of the brain", n)
				}
				w.stop(t)
			}
		})
	}
	t.Run("three hours later, a job without a home", func(t *testing.T) {
		cp := openDB(t, copies["the note given"])
		path := filepath.Join(t.TempDir(), "copy.db")
		if err := cp.Snapshot(t.Context(), path); err != nil {
			t.Fatal(err)
		}
		db := openDB(t, path)
		change(t, db, "DELETE FROM app_messages WHERE sender = 'assistant'")
		change(t, db, "DELETE FROM items WHERE type = 'front.block' AND json_extract(data, '$.target') IS NOT NULL")
		change(t, db, "DELETE FROM app_jobs")
		change(t, db, "UPDATE items SET ts = ts - 3 * 3600000 WHERE ts > (SELECT max(ts) FROM items) - 3600000")
		w := run(t, db, passing(), options{})
		w.heard(t, nil, nil) // the news is too old, as before
	})
	t.Run("given too often", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "copy.db")
		if err := openDB(t, copies["the note given"]).Snapshot(t.Context(), path); err != nil {
			t.Fatal(err)
		}
		db := openDB(t, path)
		change(t, db, "DELETE FROM app_messages WHERE sender = 'assistant'")
		change(t, db, "DELETE FROM items WHERE type = 'front.block' AND json_extract(data, '$.target') IS NOT NULL")
		for i := range 3 {
			change(t, db, `INSERT INTO items (id, ts, trace, span, thread, type, source, actor, data)
				SELECT ?1 || substr(id, 3), ts, trace, 'x', thread, type, source, actor, json_object('id', json_extract(data, '$.ID'), 'short', 'n1')
				FROM items WHERE type = 'brain.note' AND json_extract(data, '$.ID') IS NOT NULL`, fmt.Sprintf("7%d", i+1))
		}
		m := passing()
		m.noteText = func(string, string) string { t.Error("the model was given the note again"); return "" }
		w := run(t, db, m, options{})
		w.heard(t, []string{"News."}, nil)
	})
}

// asking is a brain whose job asks, and says what the answer makes it do.
func asking(wait float64) *jobBrain {
	return &jobBrain{fn: func(n int, env string, call callTool) {
		switch {
		case n == 1:
			call("ask", map[string]any{"question": "Delete it?", "wait_minutes": wait})
		case strings.Contains(env, "No answer by"), strings.Contains(env, "gets no answer"):
			tell(call, "Dropped.")
		default:
			tell(call, "Deleted.")
		}
	}}
}

const answered = `type = 'brain.ask_end' AND json_extract(data, '$.outcome') = 'answered'`

// TestQuestionInBothPlaces: an earlier version asked a job's question in the app
// and on Telegram. An answer in either closes it for both, what the job then says
// comes in the app alone, and words in the other place answer it no second time.
func TestQuestionInBothPlaces(t *testing.T) {
	t.Parallel()
	inApp := func(reply bool) func(*testing.T, *wisp, int64, applog.Row) {
		return func(t *testing.T, w *wisp, client int64, q applog.Row) {
			to := int64(0)
			if reply {
				to = q.ID
			}
			w.send(t, client, "yes", to)
		}
	}
	onTelegram := func(reply bool) func(*testing.T, *wisp, int64, applog.Row) {
		return func(t *testing.T, w *wisp, client int64, q applog.Row) {
			to := ""
			if reply {
				to = q.Re // the note its message on Telegram carried
			}
			w.on(t, "telegram_chat", fmt.Sprintf("tg-%d", client), "yes", to)
		}
	}
	for _, tc := range []struct {
		name          string
		first, second func(*testing.T, *wisp, int64, applog.Row)
	}{
		{"in the app, then on Telegram", inApp(false), onTelegram(false)},
		{"a reply in the app, then one on Telegram", inApp(true), onTelegram(true)},
		{"on Telegram, then in the app", onTelegram(false), inApp(false)},
		{"a reply on Telegram, then one in the app", onTelegram(true), inApp(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			w := run(t, db, passing(), options{brain: asking(30)})
			w.send(t, 1, "new clean-up", 0)
			w.heard(t, []string{"Delete it?"}, nil)
			w.outside(t, "Delete it?")
			q := w.rows(t)[1]
			time.Sleep(1100 * time.Millisecond) // times count in whole seconds
			tc.first(t, w, 2, q)
			w.heard(t, []string{"Delete it?", "Deleted."}, nil)
			if n := w.count(t, db, answered); n != 1 {
				t.Errorf("answered %d times", n)
			}
			tc.second(t, w, 3, q)
			waitFor(t, "a turn for the second answer", func() bool { return len(w.told(t))+len(w.tg.sent()) > 2 })
			if n := w.count(t, db, answered); n != 1 {
				t.Errorf("after the second answer: answered %d times", n)
			}
		})
	}
}

// TestQuestionNobodyAnswers: the question is asked in the app alone, and what the
// job says when nobody answers comes there too.
func TestQuestionNobodyAnswers(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Brain.AskWait = map[string]time.Duration{"normal": 2 * time.Second}
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	w := run(t, db, passing(), options{brain: asking(0)})
	w.send(t, 1, "new clean-up", 0)
	w.heard(t, []string{"Delete it?"}, nil)
	w.heard(t, []string{"Delete it?", "Dropped."}, nil)
}

// TestQuestionOverAtTheStart: a stop kept a question from the Front, and it ran
// out, or was closed, before the next start: nobody is asked it then.
func TestQuestionOverAtTheStart(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]string{
		"open": "",
		"ran out": `UPDATE items SET data = json_set(data, '$.Expires', '2020-01-01T00:00:00Z')
			WHERE type = 'brain.note' AND json_extract(data, '$.ID') IS NOT NULL`,
		"closed": `INSERT INTO items (id, ts, trace, span, thread, type, source, actor, data)
			SELECT '71' || substr(id, 3), ts, trace, '', thread, 'brain.ask_end', '', actor,
				json_object('outcome', 'dropped', 'note', json_extract(data, '$.ID'))
			FROM items WHERE type = 'brain.note' AND json_extract(data, '$.ID') IS NOT NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			path := filepath.Join(t.TempDir(), "killed.db")
			m := passing()
			var w *wisp
			given := make(chan struct{})
			m.noteText = func(string, string) string {
				waitFor(t, "a question that is saved", func() bool {
					s := w.sessions()
					return len(s) == 1 && s[0].State == brain.StateWaiting
				})
				time.Sleep(50 * time.Millisecond)
				w.items.Flush()
				if err := db.Snapshot(context.Background(), path); err != nil {
					t.Error(err)
				}
				close(given)
				return `<none re="n1" why="test"/>`
			}
			w = run(t, db, m, options{brain: asking(30)})
			w.send(t, 1, "new clean-up", 0)
			within(t, 20*time.Second, "the note", func() { <-given })
			w.stop(t)

			db = openDB(t, path)
			want := []string{"Delete it?"}
			if prepare != "" {
				change(t, db, prepare)
				want = nil
			}
			w = run(t, db, passing(), options{})
			w.heard(t, want, nil)
		})
	}
}

// workers is one worker of a job, which asks for permissions.
type workers struct {
	mu      sync.Mutex
	in      worker.Info
	fn      func(worker.Event)
	decided []string
}

func (f *workers) Start(_ context.Context, spec worker.Spec) (worker.Info, error) {
	f.mu.Lock()
	f.in = worker.Info{ID: "w-1", Operator: spec.Operator, Thread: spec.Thread, Phase: worker.PhaseWorking}
	in, fn := f.in, f.fn
	f.mu.Unlock()
	fn(worker.Event{Kind: worker.EventStarted, Worker: in})
	return in, nil
}

func (f *workers) Get(string) (worker.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := f.in
	in.Pending = slices.Clone(in.Pending)
	return in, nil
}

func (f *workers) Screen(context.Context, string, int) (string, error) { return "", nil }
func (f *workers) Send(context.Context, string, string) error          { return nil }

func (f *workers) Decide(_, permission string, allow, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decided = append(f.decided, fmt.Sprintf("%s %v", permission, allow))
	f.in.Pending = slices.DeleteFunc(f.in.Pending, func(p worker.Permission) bool { return p.ID == permission })
	return nil
}

func (f *workers) Stop(context.Context, string) (worker.Info, error) { return f.Get("") }

func (f *workers) Listen(_ string, fn func(worker.Event)) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fn = fn
	return func() {}
}

func (f *workers) ask(id string) {
	p := worker.Permission{ID: id, Tool: "Bash", Summary: "Bash: make " + id, Asked: time.Now()}
	f.mu.Lock()
	f.in.Pending = append(f.in.Pending, p)
	in, fn := f.in, f.fn
	f.mu.Unlock()
	fn(worker.Event{Kind: worker.EventPermission, Worker: in, Permission: &p})
}

func (f *workers) decisions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.decided)
}

// TestPermissionInBothPlaces: an earlier version asked about a worker's requests
// in the app and on Telegram. A yes in both allows it once and not the next request, which a
// reply to the old question in the app doesn't allow either.
func TestPermissionInBothPlaces(t *testing.T) {
	t.Parallel()
	f := &workers{}
	b := &jobBrain{fn: func(n int, env string, call callTool) {
		if n == 1 {
			call("start_worker", map[string]any{"goal": "Deploy it."})
			tell(call, "Started.")
			return
		}
		// It tries to allow whatever is asked for, and asks when it may not.
		in, _ := f.Get("")
		for _, p := range in.Pending {
			if out := call("decide_permission", map[string]any{"worker": "w-1", "permission": p.ID, "allow": true}); out != "Allowed once." {
				call("ask", map[string]any{"question": "May it do " + p.ID + "?", "urgency": "high", "permissions": []string{"w-1/" + p.ID}})
			}
		}
	}}
	w := run(t, seeded(t), passing(), options{brain: b, workers: f})
	w.send(t, 1, "new deploy", 0)
	w.heard(t, []string{"Started."}, nil)
	f.ask("p1")
	w.heard(t, []string{"Started.", "May it do p1?"}, nil)
	w.outside(t, "May it do p1?")
	first := w.rows(t)[2]
	if got := f.decisions(); len(got) != 0 {
		t.Fatalf("decided %q before any answer", got)
	}
	time.Sleep(1100 * time.Millisecond)
	w.send(t, 2, "yes", 0)
	// Newer words that come before the job used the yes would hold it up.
	waitFor(t, "a decision", func() bool { return len(f.decisions()) > 0 })
	w.on(t, "telegram_chat", "tg-1", "yes", first.Re)
	w.settled(t)
	time.Sleep(200 * time.Millisecond)
	if got := f.decisions(); !slices.Equal(got, []string{"p1 true"}) {
		t.Fatalf("decided %q", got)
	}

	w.send(t, 3, "go on", 0) // the job is the app's again
	w.settled(t)
	w.askedBoth(t, f, "p2")
	time.Sleep(1100 * time.Millisecond)
	w.send(t, 4, "yes", first.ID) // to the first question
	w.settled(t)
	time.Sleep(300 * time.Millisecond)
	if got := f.decisions(); len(got) != 1 {
		t.Fatalf("a yes to the first question: decided %q", got)
	}
	rows := w.rows(t)
	i := slices.IndexFunc(rows, func(r applog.Row) bool { return r.Text == "May it do p2?" })
	time.Sleep(1100 * time.Millisecond)
	w.on(t, "telegram_chat", "tg-2", "yes", rows[i].Re)
	waitFor(t, "the second decision", func() bool { return len(f.decisions()) > 1 })
	time.Sleep(200 * time.Millisecond)
	if got := f.decisions(); !slices.Equal(got, []string{"p1 true", "p2 true"}) {
		t.Errorf("decided %q", got)
	}
}

// TestJobsMove: words from Telegram take a job there, and words from the app
// back; a job asked on Telegram never comes to the app.
func TestJobsMove(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, passing(), options{brain: tells("News.")})
	w.on(t, "telegram_chat", "tg-1", "new job", "")
	w.heard(t, nil, []string{"News."})
	if n := w.count(t, db, `type = 'runtime.guard'`); n != 0 {
		t.Errorf("%d guards for a job that has nothing to do with the app", n)
	}
	if _, err := w.app.Job(t.Context(), "me", w.sessions()[0].Thread); !errors.Is(err, applog.ErrNoRow) {
		t.Errorf("it has a home: %v", err)
	}
	w.jobDone(t)
	w.send(t, 1, "more", 0)
	w.heard(t, []string{"News."}, []string{"News."})
	w.jobDone(t)
	w.on(t, "telegram_chat", "tg-2", "more", "")
	w.heard(t, []string{"News."}, []string{"News.", "News."})
}

// TestJobFromBefore: a job that was given before homes were kept answers where
// news goes, as it did.
func TestJobFromBefore(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	let := make(chan struct{})
	w := run(t, db, passing(), options{brain: &jobBrain{fn: func(_ int, _ string, call callTool) {
		<-let
		tell(call, "News.")
	}}})
	w.send(t, 1, "new job", 0)
	waitFor(t, "a job", func() bool { return w.jobs() > 0 })
	w.settled(t)
	change(t, db, "DELETE FROM app_jobs")
	close(let)
	w.heard(t, nil, []string{"News."})
}

// TestSourceRemoved: without the app's source in the setup the answers of its
// jobs go where news goes. The homes stay, and count again once it is back.
func TestSourceRemoved(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	with, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	without := with
	without.Catalog.Sources = slices.DeleteFunc(slices.Clone(with.Catalog.Sources), func(s front.Source) bool { return s.Channel == front.ChannelApp })
	save := func(d setup.Data) {
		if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
			t.Fatal(err)
		}
	}
	w := run(t, db, passing(), options{brain: tells("News.")})
	w.send(t, 1, "new job", 0)
	w.heard(t, []string{"News."}, nil)
	w.jobDone(t)
	thread := w.sessions()[0].Thread
	save(without)
	w.lm.Changed(t.Context())
	if err := w.lm.Wake("me", thread, "go on"); err != nil {
		t.Fatal(err)
	}
	w.heard(t, []string{"News."}, []string{"News."})
	w.jobDone(t)
	save(with)
	w.lm.Changed(t.Context())
	if err := w.lm.Wake("me", thread, "go on"); err != nil {
		t.Fatal(err)
	}
	w.heard(t, []string{"News.", "News."}, []string{"News."})
}

// TestJobBegunForANote: it inherits the home, also when wisp is killed before
// the brain gets it.
func TestJobBegunForANote(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	follow := func() *model {
		m := passing()
		pass := m.noteText
		m.noteText = func(id, text string) string {
			if text == "News." {
				return pass(id, text) + fmt.Sprintf(`<task re=%q>follow up</task>`, id)
			}
			return pass(id, text)
		}
		return m
	}
	b := func() *jobBrain {
		return &jobBrain{fn: func(_ int, env string, call callTool) {
			if strings.Contains(env, "follow up") {
				tell(call, "Followed up.")
				return
			}
			tell(call, "News.")
		}}
	}
	var w *wisp
	var once sync.Once
	w = run(t, db, follow(), options{brain: b(), homes: func(tasks []front.Task) error {
		if tasks[0].Source == "" {
			once.Do(func() {
				w.jobDone(t)
				w.items.Flush()
				if err := db.Snapshot(context.Background(), path); err != nil {
					t.Error(err)
				}
			})
		}
		return nil
	}})
	w.send(t, 1, "new job", 0)
	want := []string{"News.", "Followed up."}
	w.heard(t, want, nil)
	w.stop(t)
	db = openDB(t, path)
	for range 2 {
		w = run(t, db, follow(), options{brain: b()})
		w.heard(t, want, nil)
		w.stop(t)
	}
}

// TestHomeNotWritten: the home of a job can't be written, so the brain doesn't
// get the task yet. The message's answer and its task come once, later.
func TestHomeNotWritten(t *testing.T) {
	t.Parallel()
	var tries atomic.Int32
	m := passing()
	w := run(t, seeded(t), m, options{brain: tells("News."), homes: func([]front.Task) error {
		if tries.Add(1) < 3 {
			return errors.New("the disk is full")
		}
		return nil
	}})
	w.send(t, 1, "new job", 0)
	w.heard(t, []string{"News."}, nil)
	if n, turns := w.jobs(), m.turns.Load(); n != 1 || turns != 1 {
		t.Errorf("%d jobs, %d turns", n, turns)
	}
}

// TestNewsAfterAKill: news that the setup sends to the app is there after a kill
// between its items and its row, also for an operator who has sent nothing.
func TestNewsAfterAKill(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	m := newsToTheApp(t, db)
	path := filepath.Join(t.TempDir(), "killed.db")
	var w *wisp
	var deliveries atomic.Int32
	w = run(t, db, m, options{brain: tells("News."), at: func(step string) {
		if step == "before delivery 1" && deliveries.Add(1) == 2 { // the first is the reply
			w.jobDone(t)
			w.items.Flush()
			if err := db.Snapshot(context.Background(), path); err != nil {
				t.Error(err)
			}
		}
	}})
	w.send(t, 1, "do it", 0)
	w.heard(t, []string{"On it.", "News."}, nil)
	w.stop(t)
	db = openDB(t, path)
	change(t, db, "DELETE FROM app_messages WHERE sender = 'operator'")
	for range 2 {
		w = run(t, db, m, options{})
		w.heard(t, []string{"On it.", "News."}, nil)
		if w.lm.Running() {
			t.Error("the assistants were started")
		}
		w.stop(t)
	}
}

// TestQuestionSeenLate: a kill kept a question from the app that an earlier
// version asked on Telegram too. It counts as shown from when the app had it, and
// a yes after that answers it.
func TestQuestionSeenLate(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	var w *wisp
	w = run(t, db, passing(), options{brain: asking(30), at: func(step string) {
		if step != "before delivery 1" {
			return
		}
		waitFor(t, "a question that is saved", func() bool {
			s := w.sessions()
			return len(s) == 1 && s[0].State == brain.StateWaiting
		})
		time.Sleep(100 * time.Millisecond)
		w.items.Flush()
		if err := db.Snapshot(context.Background(), path); err != nil {
			t.Error(err)
		}
	}})
	w.send(t, 1, "new clean-up", 0)
	w.heard(t, []string{"Delete it?"}, nil)
	thread := w.sessions()[0].Thread
	w.stop(t)

	db = openDB(t, path)
	change(t, db, "UPDATE items SET data = json_set(data, '$.asked', json('true')) WHERE type = 'front.block' AND json_extract(data, '$.text') = 'Delete it?'")
	restart := time.Now()
	b := asking(30)
	b.n = map[string]int{thread: 1}
	w = run(t, db, passing(), options{brain: b})
	waitFor(t, "a question that counts as shown since the restart", func() bool {
		s := w.sessions()
		return len(w.told(t)) == 1 && len(s) == 1 && s[0].Question != nil && s[0].Question.Seen["ios"].After(restart)
	})
	if j, err := w.app.Job(t.Context(), "me", thread); err != nil || j.AskedOut != w.rows(t)[1].ID {
		t.Errorf("home %+v, %v", j, err)
	}
	time.Sleep(1100 * time.Millisecond)
	w.send(t, 2, "yes", w.rows(t)[1].ID)
	w.heard(t, []string{"Delete it?", "Deleted."}, nil)
}

// TestNewsWaitingAtAStop: news that couldn't be stored, and still waited when
// wisp was stopped, is in the app after the next start.
func TestNewsWaitingAtAStop(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	m := newsToTheApp(t, db)
	db, lock := locked(t, db)
	var w *wisp
	var before, after atomic.Int32
	unlock, tried := make(chan func(), 1), make(chan struct{})
	w = run(t, db, m, options{brain: tells("News."), at: func(step string) {
		switch {
		case step == "before delivery 1" && before.Add(1) == 2:
			w.jobDone(t)
			w.items.Flush()
			unlock <- lock()
		case step == "after delivery 1" && after.Add(1) == 2:
			close(tried)
		}
	}})
	w.send(t, 1, "do it", 0)
	var open func()
	within(t, 20*time.Second, "the job", func() { open = <-unlock })
	defer open()
	within(t, 20*time.Second, "the delivery", func() { <-tried })
	stopped := make(chan struct{})
	go func() { defer close(stopped); w.stop(t) }()
	time.Sleep(200 * time.Millisecond)
	if got := w.told(t); !slices.Equal(got, []string{"On it."}) {
		t.Fatalf("it was stored: %q", got)
	}
	open()
	within(t, 30*time.Second, "the stop", func() { <-stopped })
	w = run(t, db, m, options{})
	w.heard(t, []string{"On it.", "News."}, nil)
}

// TestFilesAfterAKill: what a job with a home said is in its items when wisp is
// killed, and has no rows yet. The start stores it with its files, once: those
// of the job's words, and those that went out by themselves, which are in the
// item of their guard. A file that is gone or damaged holds up nothing: the
// tasks of notes and the messages behind it have their turn.
func TestFilesAfterAKill(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files int
		guard bool // the files went out by themselves
		harm  func(w *wisp, a attachment.Attachment) error
		gone  bool // the first file
	}{
		{name: "one file", files: 1},
		{name: "several files", files: 3},
		{name: "files by themselves", files: 2, guard: true},
		{name: "a file by itself", files: 1, guard: true},
		{name: "a file that is gone", files: 2, gone: true, harm: func(w *wisp, a attachment.Attachment) error {
			return w.store.Remove("me", a.ID)
		}},
		{name: "a damaged file", files: 2, harm: func(w *wisp, a attachment.Attachment) error {
			_, path, err := w.store.Path("me", a.ID)
			if err != nil {
				return err
			}
			return errors.Join(os.Remove(path), os.Mkdir(path, 0o700)) // it is there and can't be read
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			w := run(t, db, &model{say: echo}, options{held: true})
			asked := w.send(t, 1, "make a plan", 0)
			if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
				return tx.SetJob("job-1", applog.Job{Source: front.SourceApp, Row: asked.ID, Chat: applog.QuickChat})
			}); err != nil {
				t.Fatal(err)
			}
			change(t, db, "UPDATE app_messages SET state = 'done'")
			var files []map[string]any
			var ids []string
			for i := range tc.files {
				a := w.made(t, fmt.Sprintf("plan%d.txt", i), []byte("a plan"))
				ids = append(ids, a.ID)
				files = append(files, map[string]any{"id": a.ID, "kind": a.Kind, "name": a.Name, "mime": a.MIME, "size": a.Size})
				if i == 0 && tc.harm != nil {
					if err := tc.harm(w, a); err != nil {
						t.Fatal(err)
					}
				}
			}
			item := func(kind string, data map[string]any) {
				at := time.Now()
				w.items.Emit(trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Span: "turn1", Thread: "job-1", Type: kind,
					Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "test"}, Data: data})
			}
			text := "Here it is."
			to := map[string]string{"kind": front.KindSend, "target": front.SourceApp}
			if tc.guard {
				text = ""
				item("runtime.guard", map[string]any{"rule": "files go in writing", "re": "note-1", "n": 2, "job": "job-1", "after": to, "files": files})
				// The item of a guard that only changed a block is no delivery.
				item("runtime.guard", map[string]any{"rule": "answers stay in the app", "re": "note-1", "after": to})
			} else {
				item("front.block", map[string]any{"kind": front.KindSend, "target": front.SourceApp, "re": "note-1", "text": text, "n": 1,
					"job": "job-1", "files": files})
			}
			item("front.block", map[string]any{"kind": front.KindTask, "re": "note-1", "text": "go on", "new": true, "job": "job-1"})
			w.stop(t)

			for i := range 2 {
				w = run(t, db, &model{say: echo}, options{})
				w.send(t, int64(2+i), "and?", 0)
				w.settled(t)
				waitFor(t, "the note's task", func() bool { return w.jobs() == 1 })
				var got []applog.Row
				for _, r := range w.rows(t) {
					if r.Re == "note-1" {
						got = append(got, r)
					}
				}
				if len(got) != tc.files {
					t.Fatalf("%d rows for %d files", len(got), tc.files)
				}
				for i, r := range got {
					want := ""
					if i == 0 {
						want = text
					}
					f := r.Attachment
					if r.Text != want || r.ReplyTo != asked.ID || r.File != ids[i] || f == nil || f.Gone() != (tc.gone && i == 0) {
						t.Errorf("row %d: %+v, file %+v", i, r, f)
					}
					if r.Group.Size != tc.files && tc.files > 1 || r.Group.Key != got[0].Group.Key {
						t.Errorf("row %d: group %+v", i, r.Group)
					}
				}
				if got := w.told(t); got[len(got)-1] != "Re: and?" {
					t.Errorf("told %q", got)
				}
				w.stop(t)
			}
		})
	}
}

// TestJobAskedWithAGroup: a job asked with several files answers their first
// row, also when wisp was killed before the brain had its task. The answer and
// the task come once, however many rows the message has.
func TestJobAskedWithAGroup(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	path := filepath.Join(t.TempDir(), "killed.db")
	var once sync.Once
	m := passing()
	m.say = func(id, _ string) string {
		return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>On it.</reply><task re=%[1]q>Look at them.</task>`, id)
	}
	check := func(w *wisp) {
		t.Helper()
		w.settled(t)
		w.heard(t, []string{"On it.", "News."}, nil)
		if got := w.replied(t); !slices.Equal(got, []int64{1, 1}) {
			t.Errorf("replies to %v", got)
		}
		if n := w.jobs(); n != 1 {
			t.Errorf("%d jobs", n)
		}
	}
	w := run(t, db, m, options{brain: tells("News."), idle: time.Minute, most: time.Minute, at: func(step string) {
		if step == "answer written" {
			once.Do(func() {
				if err := db.Snapshot(context.Background(), path); err != nil {
					t.Error(err)
				}
			})
		}
	}})
	for _, i := range []int{2, 0, 1} { // the first to come isn't the group's first
		w.sendPart(t, i, 3)
	}
	check(w)
	w.stop(t)

	w = run(t, openDB(t, path), m, options{brain: tells("News.")})
	check(w)
	if n := m.turns.Load(); n != 1 {
		t.Errorf("%d turns", n)
	}
}

// TestAssign: which task gives a job a home, keeps it and takes it away.
func TestAssign(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), passing(), options{held: true})
	sent := w.send(t, 7, "hello", 0)
	var asked applog.Row
	if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
		rows, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromAssistant, Text: "Delete it?", Re: "note-1", Turn: "x", N: 1, Part: 1})
		asked = rows[0]
		return err
	}); err != nil {
		t.Fatal(err)
	}
	home := applog.Job{Source: front.SourceApp, Row: 99, Chat: 1}
	open := applog.Job{Source: front.SourceApp, Row: 99, Chat: 1, AskedOut: asked.ID}
	here := applog.Job{Source: front.SourceApp, Row: sent.ID, Chat: 1}
	for _, tc := range []struct {
		name   string
		before map[string]applog.Job
		task   front.Task
		want   map[string]applog.Job
	}{
		{"new, from the app", nil, front.Task{Re: "app-7", Source: front.SourceApp, Thread: "j", New: true}, map[string]applog.Job{"j": here}},
		{"from the app, asked elsewhere", nil, front.Task{Re: "app-7", Source: front.SourceApp, Thread: "j"}, map[string]applog.Job{"j": here}},
		{"from the app, a question open", map[string]applog.Job{"j": open}, front.Task{Re: "app-7", Source: front.SourceApp, Thread: "j"},
			map[string]applog.Job{"j": {Source: front.SourceApp, Row: sent.ID, Chat: 1, AskedOut: asked.ID}}},
		{"new, from Telegram", nil, front.Task{Re: "tg-1", Source: "telegram_chat", Thread: "j", New: true}, nil},
		{"from Telegram", map[string]applog.Job{"j": home}, front.Task{Re: "tg-1", Source: "telegram_chat", Thread: "j"}, nil},
		{"someone else's words in the web chat", map[string]applog.Job{"j": home}, front.Task{Re: "web-1", Source: "web_chat", Thread: "j", ByOther: true}, map[string]applog.Job{"j": home}},
		{"forwarded on Telegram", map[string]applog.Job{"j": home}, front.Task{Re: "tg-1", Source: "telegram_chat", Thread: "j", Forwarded: true}, map[string]applog.Job{"j": home}},
		{"an answer on Telegram", map[string]applog.Job{"j": open}, front.Task{Re: "tg-1", Source: "telegram_chat", Thread: "j"}, map[string]applog.Job{"j": open}},
		{"a reply to it on Telegram", map[string]applog.Job{"j": open}, front.Task{Re: "tg-1", Source: "telegram_chat", Thread: "j", ReplyTo: "note-1"},
			map[string]applog.Job{"j": open}},
		{"a reply to something else", map[string]applog.Job{"j": open}, front.Task{Re: "tg-1", Source: "telegram_chat", Thread: "j", ReplyTo: "note-0"}, nil},
		{"for a note of its own", map[string]applog.Job{"j": open}, front.Task{Re: "note-1", Thread: "j", Job: "j"}, map[string]applog.Job{"j": open}},
		{"new, for a note", map[string]applog.Job{"j": open}, front.Task{Re: "note-1", Thread: "k", Job: "j", New: true}, map[string]applog.Job{"j": open, "k": home}},
		{"new, for a note without a home", nil, front.Task{Re: "note-1", Thread: "k", Job: "j", New: true}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
				for _, j := range []string{"j", "k"} {
					if err := tx.DropJob(j); err != nil {
						return err
					}
				}
				for j, h := range tc.before {
					if err := tx.SetJob(j, h); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := w.gw.Assign(t.Context(), "me", tc.task); err != nil {
				t.Fatal(err)
			}
			got := map[string]applog.Job{}
			for _, j := range []string{"j", "k"} {
				h, err := w.app.Job(t.Context(), "me", j)
				if err == nil {
					got[j] = h
				} else if !errors.Is(err, applog.ErrNoRow) {
					t.Fatal(err)
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("homes %+v, want %+v", got, tc.want)
			}
			if h, err := w.gw.Home(t.Context(), "another", "j"); h != "" || err != nil {
				t.Errorf("another operator's job has the home %q, %v", h, err)
			}
		})
	}
}
