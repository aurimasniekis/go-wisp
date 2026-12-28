package iosapp_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/talksort"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func openDB(t *testing.T, path string) *store.DB {
	t.Helper()
	storetest.Seed(t, path)
	db, err := store.Open(t.Context(), store.Options{Path: path, Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seeded(t *testing.T) *store.DB {
	t.Helper()
	db := openDB(t, filepath.Join(t.TempDir(), "wisp.db"))
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	d.Brain.Image = "brain:test"
	if _, err := setup.Seed(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	return db
}

var (
	msgRef  = regexp.MustCompile(`<msg id="(m\d+)"[^>]*>([^<]*)</msg>`)
	noteRef = regexp.MustCompile(`<note id="(n\d+)"`)
)

// model is a Front model. It answers a message by say, which gets its short id
// and text.
type model struct {
	say   func(id, text string) string
	turns atomic.Int32
	mu    sync.Mutex
	envs  []string
	// note, when set, answers a note, by its short id; else it is held back.
	note func(id string) string
	// noteText, when set, answers a note, by its short id and text.
	noteText func(id, text string) string
	// before, when set, runs as a turn with a message starts, with its context.
	before func(ctx context.Context) error
}

func (m *model) Turn(ctx context.Context, env string) (front.Answer, error) {
	m.mu.Lock()
	m.envs = append(m.envs, env)
	m.mu.Unlock()
	var raw strings.Builder
	for _, n := range noteRef.FindAllStringSubmatch(env, -1) {
		if m.noteText != nil {
			full := fullNote.FindAllStringSubmatch(env, -1)
			i := slices.IndexFunc(full, func(f []string) bool { return f[1] == n[1] })
			raw.WriteString(m.noteText(n[1], full[i][2]))
			continue
		}
		if m.note != nil {
			raw.WriteString(m.note(n[1]))
			continue
		}
		fmt.Fprintf(&raw, `<none re=%q why="test"/>`, n[1])
	}
	if msgs := msgRef.FindAllStringSubmatch(env, -1); len(msgs) > 0 {
		m.turns.Add(1)
		if m.before != nil {
			if err := m.before(ctx); err != nil {
				return front.Answer{}, err
			}
		}
		for _, x := range msgs {
			raw.WriteString(m.say(x[1], x[2]))
		}
	}
	return front.Answer{Raw: raw.String(), SessionID: "s1", Model: "test"}, nil
}

func (m *model) Close() error { return nil }

func (m *model) sent() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.envs, "\n")
}

// echo answers with the message's own words.
func echo(id, text string) string {
	return fmt.Sprintf(`<reply to="ios_client" re=%q>Re: %s</reply>`, id, text)
}

// idleBrain is a brain whose turns last until they are cut.
type idleBrain struct{}

func (idleBrain) Start(context.Context, brain.StartSpec) (brain.Conversation, error) {
	return idleBrain{}, nil
}

func (idleBrain) Turn(ctx context.Context, _ string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	<-ctx.Done()
	return brain.TurnResult{}, ctx.Err()
}

func (idleBrain) Close() error { return nil }

// telegram is a gateway that keeps what is sent there.
type telegram struct {
	mu  sync.Mutex
	got []string
}

func (g *telegram) Channel() string { return "telegram" }

func (g *telegram) Deliver(_ context.Context, _ persona.Operator, d front.Delivery, _ string) error {
	g.mu.Lock()
	g.got = append(g.got, d.Text)
	g.mu.Unlock()
	d.Arrived(d.Target)
	return nil
}

func (g *telegram) sent() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.got)
}

// watched is the app's gateway, with at called around each delivery.
type watched struct {
	*iosapp.Gateway
	at func(step string)
}

func (g watched) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	g.at(fmt.Sprintf("before delivery %d", d.N))
	err := g.Gateway.Deliver(ctx, op, d, turn)
	g.at(fmt.Sprintf("after delivery %d", d.N))
	return err
}

// writes is the item sink, with at called once an answer is written, and a
// write that fails while refuse says so.
type writes struct {
	*trace.DBSink
	at     func(step string)
	refuse *atomic.Bool
}

// Emit calls at once the item that a job's turn began is in the database, before
// the turn goes on.
func (w writes) Emit(it trace.Item) {
	w.DBSink.Emit(it)
	if it.Type == "brain.turn" {
		w.Flush()
		w.at("job's turn written")
	}
}

func (w writes) EmitAll(items []trace.Item) func(context.Context) error {
	if !w.refuse.Load() {
		stored := w.DBSink.EmitAll(items)
		return func(ctx context.Context) error {
			err := stored(ctx)
			w.at("answer written")
			return err
		}
	}
	var stored func(context.Context) error
	return func(ctx context.Context) error {
		if w.refuse.Load() {
			return errors.New("the disk is full")
		}
		if stored == nil {
			stored = w.DBSink.EmitAll(items)
		}
		return stored(ctx)
	}
}

// wisp is one run over a database.
type wisp struct {
	lm     *live.Manager
	gw     *iosapp.Gateway
	app    *applog.Log
	store  *attachment.Store
	files  *appfiles.Files
	items  *trace.DBSink
	tg     *telegram
	refuse atomic.Bool
	cancel context.CancelFunc
	once   sync.Once
}

type options struct {
	at  func(step string)
	now func() time.Time
	// held doesn't start the gateway.
	held bool
	// down, when set and true, says that Docker is unavailable: the assistant
	// starts without its brain.
	down *atomic.Bool
	// brain is the brain's engine; idleBrain when nil.
	brain   brain.Engine
	workers brain.Workers
	// manager is the gateway's Workers, and lost its LostWorkers.
	manager iosapp.Workers
	lost    time.Duration
	// homes, when set, is called before homes are written; its error is theirs.
	homes func(tasks []front.Task) error
	// idle and most are how long a group waits for its rows.
	idle, most time.Duration
	// speech is the voice service; hear and speak are its limits.
	speech      *voice.Holder
	hear, speak time.Duration
	// later is how long an unreadable voice message is tried again.
	later time.Duration
	// convWait is how long an item waits for its conversation.
	convWait time.Duration
	// retry is the gateway's Retry; 20 ms when zero.
	retry time.Duration
	// talkEvery is the gateway's TalkEvery.
	talkEvery time.Duration
	// sorter is the model that sorts and names talks; nil for none.
	sorter talksort.Ask
	// slow is SlowFollow, and free the files' look for room on the disk.
	slow time.Duration
	free func(dir string) (uint64, error)
}

// homes is the gateway's keeping of homes, with before called first.
type homes struct {
	*iosapp.Gateway
	before func(tasks []front.Task) error
}

func (h homes) Assign(ctx context.Context, operator string, tasks ...front.Task) error {
	if h.before != nil {
		if err := h.before(tasks); err != nil {
			return err
		}
	}
	return h.Gateway.Assign(ctx, operator, tasks...)
}

func run(t *testing.T, db *store.DB, m *model, o options) *wisp {
	t.Helper()
	if o.at == nil {
		o.at = func(string) {}
	}
	engine := o.brain
	if engine == nil {
		engine = idleBrain{}
	}
	app, err := applog.Open(t.Context(), db, applog.Options{Now: o.now})
	if err != nil {
		t.Fatal(err)
	}
	w := &wisp{app: app, items: trace.NewDBSink(db, nil), tg: &telegram{}}
	w.store = attachment.New(filepath.Join(filepath.Dir(db.Path()), "attachments"))
	w.files = appfiles.New(app, w.store, appfiles.Options{Free: o.free})
	w.gw = iosapp.New(iosapp.Config{DB: db, App: app, Files: w.files, Flush: w.items.Flush, Retry: cmp.Or(o.retry, 20*time.Millisecond),
		Poll: 10 * time.Millisecond, GroupIdle: o.idle, GroupMax: o.most,
		Voice: o.speech, HearLimit: o.hear, SpeakLimit: o.speak,
		LaterLimit: o.later, ConversationWait: o.convWait, SlowFollow: o.slow, TalkEvery: o.talkEvery, Sorter: o.sorter,
		Workers: o.manager, LostWorkers: o.lost})
	docker := func() error {
		if o.down != nil && o.down.Load() {
			return fmt.Errorf("%w: Cannot connect to the Docker daemon", assistant.ErrDockerUnavailable)
		}
		return nil
	}
	cfg := live.Config{DB: db, Items: w.gw.Items(writes{w.items, o.at, &w.refuse}), Flush: w.items.Flush, Unwritten: w.items.Unwritten,
		Homes: homes{w.gw, o.homes}, Workers: o.workers,
		Probe: func(context.Context) error { return docker() },
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(ctx context.Context, _, _ string) (front.Session, error) { return m, ctx.Err() }
			o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
				if err := docker(); err != nil {
					return nil, nil, err
				}
				return engine, func() error { return nil }, nil
			}
			return assistant.Start(ctx, d, o)
		}}
	if o.down != nil {
		cfg.After = func(time.Duration) <-chan time.Time { return time.After(20 * time.Millisecond) }
	}
	w.lm = live.New(cfg)
	w.lm.AddGateway(w.tg)
	w.lm.AddGateway(watched{w.gw, o.at})
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	context.AfterFunc(ctx, w.lm.Interrupt)
	t.Cleanup(func() { w.stop(t) })
	if !o.held {
		if err := w.gw.Start(ctx, w.lm); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// stop is a clean stop, in the order of wisp serve.
func (w *wisp) stop(t *testing.T) {
	t.Helper()
	w.once.Do(func() {
		w.cancel()
		w.lm.Drain()
		if err := w.lm.Close(); err != nil {
			t.Error(err)
		}
		w.gw.Close()
		w.items.Close()
		_ = w.app.Close()
	})
}

func (w *wisp) send(t *testing.T, client int64, text string, reply int64) applog.Accepted {
	t.Helper()
	a, _, err := w.app.Accept(t.Context(), "me", applog.Send{ClientID: client, Chat: applog.QuickChat, Written: time.Now(),
		Text: text, Format: "plain", ReplyTo: reply})
	if err != nil {
		t.Fatal(err)
	}
	w.gw.Wake("me")
	return a
}

func (w *wisp) rows(t *testing.T) []applog.Row {
	t.Helper()
	rows, _, err := w.app.History(t.Context(), "me", applog.QuickChat, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// told are the texts of the rows that aren't the operator's.
func (w *wisp) told(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, r := range w.rows(t) {
		if r.From != applog.FromOperator {
			out = append(out, r.Text)
		}
	}
	return out
}

// settled waits until no message waits for its answer.
func (w *wisp) settled(t *testing.T) {
	t.Helper()
	waitFor(t, "an end of every message", func() bool {
		open, err := w.app.Open(t.Context(), "me")
		return err == nil && len(open) == 0
	})
}

func (w *wisp) jobs() int {
	n := 0
	for _, b := range w.lm.Brains() {
		n += len(b.Sessions)
	}
	return n
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s", what)
		}
	}
}

func handOver(id, _ string) string {
	return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>One.</reply><send to="ios_client" re=%[1]q>Two.</send>`+
		`<send to="ios_client" re=%[1]q>Three.</send><task re=%[1]q>Look it up.</task>`, id)
}

// TestJobNotSaved: the job's turn began, its session couldn't be saved, and wisp
// is killed. No session has the job then, so the next start gives it again.
func TestJobNotSaved(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	change(t, db, "CREATE TRIGGER refuse BEFORE INSERT ON brain_sessions BEGIN SELECT RAISE(ABORT, 'no'); END")
	path := filepath.Join(t.TempDir(), "killed.db")
	var once sync.Once
	killed := make(chan struct{})
	w := run(t, db, &model{say: handOver}, options{at: func(step string) {
		if step == "job's turn written" {
			once.Do(func() {
				defer close(killed)
				if err := db.Snapshot(context.Background(), path); err != nil {
					t.Error(err)
				}
			})
		}
	}})
	w.send(t, 7, "look it up", 0)
	w.settled(t)
	<-killed
	w.stop(t)

	db = openDB(t, path)
	change(t, db, "DROP TRIGGER refuse")
	for range 2 {
		w = run(t, db, &model{say: handOver}, options{})
		waitFor(t, "the job", func() bool { return w.jobs() == 1 })
		time.Sleep(50 * time.Millisecond)
		if n := w.jobs(); n != 1 {
			t.Errorf("%d jobs", n)
		}
		w.stop(t)
	}
}

// TestKilledAfterEachStep copies the database at every step from the stored
// send to done, as a kill there would leave it, and starts wisp over each copy:
// every answer and the task are there once.
func TestKilledAfterEachStep(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	dir := t.TempDir()
	var mu sync.Mutex
	copies := map[string]string{}
	kill := func(step string) {
		mu.Lock()
		defer mu.Unlock()
		if copies[step] != "" {
			return // the first time counts
		}
		path := filepath.Join(dir, strings.ReplaceAll(step, " ", "-")+".db")
		if err := db.Snapshot(context.Background(), path); err != nil {
			t.Error(err)
		}
		copies[step] = path
	}
	m := &model{say: handOver, before: func(context.Context) error { kill("in the turn"); return nil }}
	w := run(t, db, m, options{at: kill, held: true})
	sent := w.send(t, 7, "look it up", 0)
	kill("stored")
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	w.settled(t)
	kill("done")
	waitFor(t, "the job's turn", func() bool { mu.Lock(); defer mu.Unlock(); return copies["job's turn written"] != "" })
	want := []string{"One.", "Two.", "Three."}
	if got := w.told(t); !slices.Equal(got, want) {
		t.Fatalf("told %q", got)
	}
	w.stop(t)

	steps := []string{"stored", "in the turn", "answer written", "before delivery 1", "after delivery 1", "before delivery 2",
		"after delivery 2", "before delivery 3", "after delivery 3", "done", "job's turn written"}
	for i, step := range steps {
		t.Run(step, func(t *testing.T) {
			path, ok := copies[step]
			if !ok {
				t.Fatal("this step never came")
			}
			db := openDB(t, path)
			for n, again := range []string{"the restart", "another restart"} {
				m := &model{say: handOver}
				w := run(t, db, m, options{})
				w.settled(t)
				waitFor(t, "the job", func() bool { return w.jobs() > 0 })
				time.Sleep(50 * time.Millisecond) // nothing more may come
				if got := w.told(t); !slices.Equal(got, want) {
					t.Errorf("after %s: told %q, want %q", again, got, want)
				}
				if n := w.jobs(); n != 1 {
					t.Errorf("after %s: %d jobs", again, n)
				}
				turns := int32(0)
				if n == 0 && i < 2 {
					turns = 1
				}
				if got := m.turns.Load(); got != turns {
					t.Errorf("after %s: %d turns, want %d", again, got, turns)
				}
				for _, r := range w.rows(t) {
					switch {
					case r.From == applog.FromOperator && r.State != applog.StateDone:
						t.Errorf("after %s: the message is %s", again, r.State)
					case r.From != applog.FromOperator && r.ReplyTo != sent.ID:
						t.Errorf("after %s: %q answers row %d", again, r.Text, r.ReplyTo)
					}
				}
				w.stop(t)
			}
		})
	}
}

// TestStopInTheTurn: a clean stop cuts the turn. The message has lost no try,
// and is answered at the next start before the one behind it.
func TestStopInTheTurn(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	turning := make(chan struct{}, 1)
	w := run(t, db, &model{say: echo, before: func(ctx context.Context) error {
		turning <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}, options{})
	w.send(t, 1, "one", 0)
	<-turning
	w.send(t, 2, "two", 0)
	waitFor(t, "the first message taken", func() bool { return w.rows(t)[0].State == applog.StateTaken })
	if s := w.rows(t)[1].State; s != applog.StateQueued {
		t.Errorf("the second message is %s", s)
	}
	w.stop(t)

	w = run(t, db, &model{say: echo}, options{held: true})
	for _, r := range w.rows(t) {
		if r.Tries != 0 || r.State == applog.StateFailed {
			t.Errorf("after the stop: %q %s, %d tries", r.Text, r.State, r.Tries)
		}
	}
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	w.settled(t)
	if got := w.told(t); !slices.Equal(got, []string{"Re: one", "Re: two"}) {
		t.Errorf("told %q", got)
	}
}

// TestSetupChangeInTheTurn: a setup change replaces the assistants while a
// message of the app is answered and another waits. Both are answered once, in
// their order, and none has failed or used up another try.
func TestSetupChangeInTheTurn(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	turning, let := make(chan struct{}, 8), make(chan struct{})
	w := run(t, db, &model{say: echo, before: func(ctx context.Context) error {
		turning <- struct{}{}
		select {
		case <-let:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}, options{})
	w.send(t, 1, "one", 0)
	<-turning
	w.send(t, 2, "two", 0)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Operators[0].CallAs = "Sam"
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	changed := make(chan struct{})
	go func() { defer close(changed); w.lm.Changed(context.Background()) }()
	time.Sleep(50 * time.Millisecond) // the change waits for the turn
	close(let)
	<-changed
	w.settled(t)
	if got := w.told(t); !slices.Equal(got, []string{"Re: one", "Re: two"}) {
		t.Errorf("told %q", got)
	}
	for _, r := range w.rows(t) {
		if r.From == applog.FromOperator && (r.State != applog.StateDone || r.Tries != 1) {
			t.Errorf("%q is %s after %d tries", r.Text, r.State, r.Tries)
		}
	}
	if ops := w.lm.Operators(); len(ops) != 1 || ops[0].CallAs != "Sam" {
		t.Errorf("the setup didn't change: %+v", ops)
	}
}

// TestAnswerNotWritten: while an answer's items can't be written nothing comes
// of it, and then all of it comes once, what goes to Telegram included.
func TestAnswerNotWritten(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	m := &model{say: func(id, _ string) string {
		return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>Sent.</reply><send to="telegram_chat" re=%[1]q>The plan.</send><task re=%[1]q>Do it.</task>`, id)
	}}
	w := run(t, db, m, options{})
	w.refuse.Store(true)
	w.send(t, 1, "send the plan to my Telegram", 0)
	waitFor(t, "a turn", func() bool { return m.turns.Load() > 0 })
	time.Sleep(100 * time.Millisecond)
	if told, sent := w.told(t), w.tg.sent(); len(told)+len(sent)+w.jobs() != 0 {
		t.Errorf("before the answer was written: %q, Telegram %q, %d jobs", told, sent, w.jobs())
	}
	w.refuse.Store(false)
	w.settled(t)
	if told, sent := w.told(t), w.tg.sent(); !slices.Equal(told, []string{"Sent."}) || !slices.Equal(sent, []string{"The plan."}) || w.jobs() != 1 {
		t.Errorf("told %q, Telegram %q, %d jobs", told, sent, w.jobs())
	}
	if n := m.turns.Load(); n != 1 {
		t.Errorf("%d turns", n)
	}
}

// TestGivenUp: a message whose tries are used up, and one older than a day, get
// no turn but a line that says so.
func TestGivenUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ago  time.Duration
		// tries were made before this start.
		tries int
		want  []string
		state string
	}{
		{"one try left", time.Hour, 2, []string{"Re: hello"}, applog.StateDone},
		{"no try left", time.Hour, 3, []string{"That did not reach the assistant."}, applog.StateFailed},
		{"a day old", 25 * time.Hour, 0, []string{"That did not reach the assistant."}, applog.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			w := run(t, db, &model{say: echo}, options{held: true, now: func() time.Time { return time.Now().Add(-tc.ago) }})
			sent := w.send(t, 1, "hello", 0)
			if err := w.app.Write(t.Context(), "me", func(tx *applog.Tx) error {
				return tx.Change(sent.ID, func(r *applog.Row) { r.Tries = tc.tries })
			}); err != nil {
				t.Fatal(err)
			}
			w.stop(t)
			w = run(t, db, &model{say: echo}, options{})
			w.settled(t)
			if got := w.told(t); !slices.Equal(got, tc.want) {
				t.Errorf("told %q, want %q", got, tc.want)
			}
			rows := w.rows(t)
			if rows[0].State != tc.state || rows[1].ReplyTo != sent.ID {
				t.Errorf("rows %+v", rows)
			}
		})
	}
}

// TestNothingToSay: a turn that says nothing ends the message without a row,
// and one that fails answers with the Front's own line.
func TestNothingToSay(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{say: func(id, _ string) string { return fmt.Sprintf(`<none re=%q why="thanks"/>`, id) }}, options{})
	w.send(t, 1, "thanks", 0)
	w.settled(t)
	if rows := w.rows(t); len(rows) != 1 || rows[0].State != applog.StateDone {
		t.Errorf("rows %+v", rows)
	}
	w = run(t, seeded(t), &model{say: echo, before: func(context.Context) error { return errors.New("the model died") }}, options{})
	w.send(t, 1, "hello", 0)
	w.settled(t)
	if rows := w.rows(t); len(rows) != 2 || rows[0].State != applog.StateDone || rows[1].From != applog.FromAssistant {
		t.Errorf("rows after a failed turn %+v", rows)
	}
}

// TestReplies: a reply says what it answers, and never names a question.
func TestReplies(t *testing.T) {
	t.Parallel()
	m := &model{say: echo}
	w := run(t, seeded(t), m, options{})
	w.send(t, 1, "is it done?", 0)
	w.settled(t)
	answer := w.rows(t)[1]
	w.send(t, 2, "sure?", answer.ID)
	w.send(t, 3, "and this?", 4711)
	w.settled(t)
	for _, want := range []string{`reply="unknown" reply_text="Re: is it done?">sure?<`, `reply="unknown">and this?<`} {
		if !strings.Contains(m.sent(), want) {
			t.Errorf("the Front wasn't given %s in\n%s", want, m.sent())
		}
	}
}

// TestWithoutTheSource: without ios_client in the setup nothing starts, and a
// message waits.
func TestWithoutTheSource(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	st := setup.NewStores(db)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Catalog.Sources = slices.DeleteFunc(d.Catalog.Sources, func(s front.Source) bool { return s.Channel == front.ChannelApp })
	if err := setup.Save(t.Context(), st, d, "test"); err != nil {
		t.Fatal(err)
	}
	w := run(t, db, &model{say: echo}, options{})
	w.send(t, 1, "hello", 0)
	time.Sleep(100 * time.Millisecond)
	if w.lm.Running() {
		t.Error("the assistants were started")
	}
	if rows := w.rows(t); len(rows) != 1 || rows[0].State != applog.StateQueued || rows[0].Tries != 0 {
		t.Errorf("rows %+v", rows)
	}
}

// TestStartsOnlyWhenUsed: a start leaves the assistants alone until the app has
// sent something, reads included.
func TestStartsOnlyWhenUsed(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{say: echo}, options{})
	if _, err := w.app.Snapshot(t.Context(), "me", 50); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if w.lm.Running() {
		t.Error("the assistants were started")
	}
	w.send(t, 1, "hello", 0)
	w.settled(t)
	if !w.lm.Running() {
		t.Error("a send didn't start the assistants")
	}
}
