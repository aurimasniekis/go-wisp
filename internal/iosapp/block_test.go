package iosapp_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// tellingBrain tells the operator "News." in each turn of a job. While down it
// starts none.
type tellingBrain struct {
	down atomic.Bool
	mu   sync.Mutex
	envs []string
}

// turns are the envelopes of its turns that have text.
func (b *tellingBrain) turns(text string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, e := range b.envs {
		if strings.Contains(e, text) {
			n++
		}
	}
	return n
}

func (b *tellingBrain) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	if b.down.Load() {
		return nil, errors.New("docker is down")
	}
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
	return tellingJob{b, cs}, nil
}

type tellingJob struct {
	b  *tellingBrain
	cs *mcp.ClientSession
}

func (j tellingJob) Turn(ctx context.Context, env string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	j.b.mu.Lock()
	j.b.envs = append(j.b.envs, env)
	j.b.mu.Unlock()
	if _, err := j.cs.CallTool(ctx, &mcp.CallToolParams{Name: "note", Arguments: map[string]any{"kind": "tell", "text": "News."}}); err != nil {
		return brain.TurnResult{}, err
	}
	return brain.TurnResult{SessionID: "b1", Model: "test"}, nil
}

func (j tellingJob) Close() error { return j.cs.Close() }

// TestToldNotDone: a follow-up whose job couldn't start, and of which the
// operator was told so, isn't done behind their back after a restart.
func TestToldNotDone(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	say := func(id, text string) string {
		switch {
		case strings.Contains(text, "first"):
			return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>On it.</reply><task re=%[1]q>Do the first thing.</task>`, id)
		case strings.Contains(text, "delete"):
			return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>On it.</reply><task re=%[1]q thread="t1">Delete the old backups.</task>`, id)
		}
		return echo(id, text)
	}
	b := &tellingBrain{}
	w := run(t, db, &model{say: say}, options{brain: b})
	w.send(t, 1, "do the first thing", 0)
	w.settled(t)
	waitFor(t, "end of the first job's turn", func() bool {
		s := w.sessions()
		return len(s) == 1 && s[0].State == brain.StateDone
	})
	b.down.Store(true)
	w.send(t, 2, "also delete the old backups", 0)
	w.settled(t)
	waitFor(t, "word that the job stopped", func() bool {
		w.items.Flush()
		return count(t, db, `type = 'brain.note' AND data LIKE '%stopped without a result%'`) > 0 // the brain's item and the Front's
	})
	w.stop(t)
	for n := range 2 {
		b := &tellingBrain{}
		w := run(t, db, &model{say: say}, options{brain: b})
		w.send(t, int64(10+n), "hello", 0)
		w.settled(t) // the tasks of before are looked at first
		time.Sleep(200 * time.Millisecond)
		if got := b.turns("Delete the old backups"); got != 0 {
			t.Errorf("start %d: %d turns with the words that were given up", n+1, got)
		}
		w.stop(t)
	}
}

func (w *wisp) sessions() (out []brain.SessionView) {
	for _, b := range w.lm.Brains() {
		out = append(out, b.Sessions...)
	}
	return out
}

func count(t *testing.T, db *store.DB, where string) (n int) {
	t.Helper()
	if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM items WHERE "+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// newsToTheApp makes the app the place for news.
func newsToTheApp(t *testing.T, db *store.DB) *model {
	t.Helper()
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Catalog.Settings.QuietTo = front.SourceApp
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	return &model{
		say: func(id, text string) string {
			if strings.Contains(text, "web") {
				return fmt.Sprintf(`<reply to="web_chat" re=%q>Yes.</reply>`, id)
			}
			return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>On it.</reply><task re=%[1]q>Do it.</task>`, id)
		},
		note: func(id string) string { return fmt.Sprintf(`<send to="ios_client" re=%q>News.</send>`, id) },
	}
}

// within fails the test unless fn ends in time.
func within(t *testing.T, limit time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("%s isn't over after %s", what, limit)
	}
}

// TestNewsInSetupChange: news is on its way to the app, in the assistant's own
// loop, as a setup change waits for that loop. The change is done, the news is
// told once, and the web chat is answered.
func TestNewsInSetupChange(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	m := newsToTheApp(t, db)
	delivering, let := make(chan struct{}), make(chan struct{})
	var deliveries atomic.Int32
	w := run(t, db, m, options{brain: &tellingBrain{}, at: func(step string) {
		if step == "before delivery 1" && deliveries.Add(1) == 2 { // the first is the reply
			close(delivering)
			<-let
		}
	}})
	w.send(t, 1, "do it", 0)
	within(t, 20*time.Second, "the job", func() { <-delivering })
	changed := make(chan struct{})
	go func() { defer close(changed); w.lm.Changed(context.Background()) }()
	time.Sleep(300 * time.Millisecond) // the change waits for the delivery
	select {
	case <-changed:
		t.Error("the change didn't wait for the delivery")
	default:
	}
	close(let)
	within(t, 20*time.Second, "the change", func() { <-changed })
	within(t, 20*time.Second, "a web chat message", func() {
		if _, err := w.lm.Message(context.Background(), "me", front.Msg{ID: "w-1", Source: "web_chat", Text: "web"}); err != nil {
			t.Error(err)
		}
	})
	w.settled(t)
	if got := w.told(t); !slices.Equal(got, []string{"On it.", "News."}) {
		t.Errorf("told %q", got)
	}
}

// locked is a copy of db, and a function that keeps every other writer out of
// it until the function it returns is called.
func locked(t *testing.T, db *store.DB) (*store.DB, func() (unlock func())) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "locked.db")
	if err := db.Snapshot(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	cp := openDB(t, path)
	other, err := store.Open(t.Context(), store.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	return cp, func() func() {
		conn, err := other.Write().Conn(context.Background())
		if err != nil {
			t.Error(err)
			return func() {}
		}
		if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
			t.Error(err)
		}
		return sync.OnceFunc(func() {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			_ = conn.Close()
		})
	}
}

// TestLockedDatabase: another process holds the database's write lock as a
// message of the app is answered. The web chat waits front.StoreWait at most,
// and once the lock is gone all of the answer comes, once.
func TestLockedDatabase(t *testing.T) {
	t.Parallel()
	db, lock := locked(t, seeded(t))
	turning, let := make(chan struct{}, 1), make(chan struct{})
	var first atomic.Bool
	m := &model{say: func(id, text string) string {
		if strings.Contains(text, "web") {
			return fmt.Sprintf(`<reply to="web_chat" re=%q>Yes.</reply>`, id)
		}
		return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>Sent.</reply><send to="telegram_chat" re=%[1]q>The plan.</send><task re=%[1]q>Do it.</task>`, id)
	}, before: func(context.Context) error {
		if first.CompareAndSwap(false, true) {
			turning <- struct{}{}
			<-let
		}
		return nil
	}}
	w := run(t, db, m, options{})
	w.send(t, 1, "send the plan to my Telegram", 0)
	<-turning
	unlock := lock()
	t.Cleanup(unlock)
	close(let)
	within(t, front.StoreWait+15*time.Second, "a web chat message behind it", func() {
		_, _ = w.lm.Message(context.Background(), "me", front.Msg{ID: "w-1", Source: "web_chat", Text: "web"})
	})
	if told, sent := w.told(t), w.tg.sent(); len(told)+len(sent)+w.jobs() != 0 {
		t.Errorf("before the answer was written: %q, Telegram %q, %d jobs", told, sent, w.jobs())
	}
	unlock()
	w.settled(t)
	time.Sleep(100 * time.Millisecond) // nothing more may come
	if told, sent := w.told(t), w.tg.sent(); !slices.Equal(told, []string{"Sent."}) || !slices.Equal(sent, []string{"The plan."}) || w.jobs() != 1 {
		t.Errorf("told %q, Telegram %q, %d jobs", told, sent, w.jobs())
	}
	if n := m.turns.Load(); n != 2 { // with the web chat's
		t.Errorf("%d turns", n)
	}
}

// TestNewsWithLockedDatabase: news for the app that can't be stored holds the
// assistant's loop front.StoreWait at most, and comes once later.
func TestNewsWithLockedDatabase(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	m := newsToTheApp(t, db)
	db, lock := locked(t, db)
	var before, after atomic.Int32
	tried := make(chan struct{})
	unlock := make(chan func(), 1)
	w := run(t, db, m, options{brain: &tellingBrain{}, at: func(step string) {
		switch {
		case step == "before delivery 1" && before.Add(1) == 2:
			unlock <- lock()
		case step == "after delivery 1" && after.Add(1) == 2:
			close(tried)
		}
	}})
	w.send(t, 1, "do it", 0)
	var open func()
	within(t, 20*time.Second, "the job", func() { open = <-unlock })
	t.Cleanup(open)
	within(t, front.StoreWait+15*time.Second, "the delivery", func() { <-tried })
	if got := w.told(t); !slices.Equal(got, []string{"On it."}) {
		t.Errorf("with the lock held: told %q", got)
	}
	open()
	waitFor(t, "news", func() bool { return len(w.told(t)) > 1 })
	time.Sleep(100 * time.Millisecond) // nothing more may come
	if got := w.told(t); !slices.Equal(got, []string{"On it.", "News."}) {
		t.Errorf("told %q", got)
	}
}

// TestTaskWithLockedDatabase: a task of before a restart, whose items can't be
// looked at, holds the operator's turn front.StoreWait at most, and isn't given.
func TestTaskWithLockedDatabase(t *testing.T) {
	t.Parallel()
	db, lock := locked(t, seeded(t))
	w := run(t, db, &model{say: func(id, _ string) string { return fmt.Sprintf(`<reply to="web_chat" re=%q>Yes.</reply>`, id) }}, options{})
	if err := w.lm.Ensure(); err != nil {
		t.Fatal(err)
	}
	unlock := lock()
	t.Cleanup(unlock)
	for range 6 { // each waits for the lock until SQLite gives up
		now := time.Now()
		w.lm.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Type: "test"})
	}
	within(t, front.StoreWait+15*time.Second, "the task", func() {
		err := w.lm.GiveTask(context.Background(), "me", front.Task{Re: "app-1", Thread: "job-1", New: true, Text: "Do it."})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("GiveTask: %v", err)
		}
	})
	if n := w.jobs(); n != 0 {
		t.Errorf("%d jobs", n)
	}
}

// TestOldButAnswered: wisp is killed with the answer written, and starts again
// when message and answer are older than a start looks back. The message hasn't
// failed; an answer it got is stored, and its task is not given any more.
func TestOldButAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		say  func(id, text string) string
		want []string
	}{
		{"nothing to say", func(id, _ string) string { return fmt.Sprintf(`<none re=%q why="thanks"/>`, id) }, nil},
		{"an answer", handOver, []string{"One.", "Two.", "Three."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			path := filepath.Join(t.TempDir(), "killed.db")
			var once sync.Once
			w := run(t, db, &model{say: tc.say}, options{at: func(step string) {
				if step == "answer written" {
					once.Do(func() {
						if err := db.Snapshot(context.Background(), path); err != nil {
							t.Error(err)
						}
					})
				}
			}})
			w.send(t, 1, "thanks", 0)
			w.settled(t)
			w.stop(t)

			db = openDB(t, path)
			// Ids begin with their time: these are older than any.
			if _, err := db.Write().ExecContext(t.Context(), "UPDATE items SET id = '00' || substr(id, 3)"); err != nil {
				t.Fatal(err)
			}
			w = run(t, db, &model{say: echo}, options{now: func() time.Time { return time.Now().Add(25 * time.Hour) }})
			w.settled(t)
			if s := w.rows(t)[0].State; s != applog.StateDone {
				t.Errorf("the message is %s", s)
			}
			if got := w.told(t); !slices.Equal(got, tc.want) {
				t.Errorf("told %q, want %q", got, tc.want)
			}
			if n := w.jobs(); n != 0 {
				t.Errorf("%d jobs", n)
			}
		})
	}
}

// TestItemNotWritten: the item that says a follow-up had its turn, or was
// dropped, can't be written at first. Until it is, the task isn't given again,
// and after a restart it isn't either.
func TestItemNotWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ   string
		down  bool // no job starts
		turns int
	}{
		{"brain.turn", false, 1},
		{"brain.dropped", true, 0},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			say := func(id, text string) string {
				thread := ""
				if strings.Contains(text, "delete") {
					thread = ` thread="t1"`
				}
				return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>On it.</reply><task re=%[1]q%[2]s>Task: %[3]s.</task>`, id, thread, text)
			}
			b := &tellingBrain{}
			w := run(t, db, &model{say: say}, options{brain: b})
			ended := func(turns int) {
				t.Helper()
				waitFor(t, "end of the job", func() bool {
					s := w.sessions()
					return len(s) == 1 && s[0].State == brain.StateDone && s[0].Turns == turns
				})
			}
			w.send(t, 1, "first", 0)
			w.settled(t)
			ended(1)
			w.items.Flush()
			if _, err := db.Write().ExecContext(t.Context(), fmt.Sprintf(
				"CREATE TRIGGER refuse BEFORE INSERT ON items WHEN NEW.type = '%s' BEGIN SELECT RAISE(ABORT, 'no'); END", tc.typ)); err != nil {
				t.Fatal(err)
			}
			b.down.Store(tc.down)
			w.send(t, 2, "delete it", 0)
			w.settled(t)
			if !tc.down {
				ended(2)
			}
			waitFor(t, "failed write", func() bool { w.items.Flush(); return w.items.Unwritten() })
			var ref string
			if err := db.Read().QueryRowContext(t.Context(), "SELECT ref FROM app_messages WHERE text = 'delete it'").Scan(&ref); err != nil {
				t.Fatal(err)
			}
			if err := w.lm.GiveTask(t.Context(), "me", front.Task{Re: ref, Thread: w.sessions()[0].Thread, Text: "Task: delete it."}); err == nil {
				t.Error("GiveTask decided without the item")
			}
			if _, err := db.Write().ExecContext(t.Context(), "DROP TRIGGER refuse"); err != nil {
				t.Fatal(err)
			}
			w.stop(t)
			if got := b.turns("Task: delete it"); got != tc.turns {
				t.Fatalf("%d turns before the restart, want %d", got, tc.turns)
			}

			b = &tellingBrain{}
			w = run(t, db, &model{say: echo}, options{brain: b})
			w.send(t, 3, "hello", 0)
			w.settled(t) // the tasks of before are looked at first
			time.Sleep(200 * time.Millisecond)
			if got := b.turns("Task: delete it"); got != 0 {
				t.Errorf("%d turns after the restart", got)
			}
		})
	}
}

// TestAnsweredWithShortKeep: wisp is killed with the answer written, and starts
// again when conversations.keep is over but the message is still there: the
// answer comes without a second turn, also when only its row is left. The job
// that was promised runs all the same.
func TestAnsweredWithShortKeep(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"answer written", "after delivery 1"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			d, err := setup.Load(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			d.Conversations.Keep = time.Hour
			if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "killed.db")
			var once sync.Once
			w := run(t, db, &model{say: func(id, _ string) string {
				return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>One.</reply><task re=%[1]q>Look it up.</task>`, id)
			}}, options{at: func(s string) {
				if s == step {
					once.Do(func() {
						if err := db.Snapshot(context.Background(), path); err != nil {
							t.Error(err)
						}
					})
				}
			}})
			w.send(t, 1, "hello", 0)
			w.settled(t)
			w.stop(t)

			db = openDB(t, path)
			q, args := "DELETE FROM items", []any(nil)
			if step == "answer written" {
				// Ids begin with their time, in ten characters.
				q, args = "UPDATE items SET id = ? || substr(id, 11)", []any{trace.NewID(time.Now().Add(-2 * time.Hour))[:10]}
			}
			if _, err := db.Write().ExecContext(t.Context(), q, args...); err != nil {
				t.Fatal(err)
			}
			m := &model{say: echo}
			w = run(t, db, m, options{now: func() time.Time { return time.Now().Add(2 * time.Hour) }})
			w.settled(t)
			if n := m.turns.Load(); n != 0 {
				t.Errorf("%d more turns", n)
			}
			if got := w.told(t); !slices.Equal(got, []string{"One."}) || w.rows(t)[0].State != applog.StateDone {
				t.Errorf("told %q, the message is %s", got, w.rows(t)[0].State)
			}
			// Later the job may have been saved before the kill.
			if n := w.jobs(); n != 1 && step == "answer written" {
				t.Errorf("%d jobs", n)
			}
		})
	}
}
