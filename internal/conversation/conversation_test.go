package conversation_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

var t0 = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type rig struct {
	t     *testing.T
	db    *store.DB
	items *trace.DBSink
	tr    *conversation.Tracker
	mem   *trace.Mem
}

func newRig(t *testing.T, db *store.DB) *rig {
	t.Helper()
	r := &rig{t: t, db: db, items: trace.NewDBSink(db, nil), mem: &trace.Mem{}}
	tr, err := conversation.New(t.Context(), conversation.Config{DB: db, Next: tee{r.items, r.mem},
		Settings: conversation.Settings{Sources: map[string]time.Duration{"web_chat": 5 * time.Minute}}})
	if err != nil {
		t.Fatal(err)
	}
	r.tr = tr
	return r
}

func (r *rig) close() {
	r.tr.Close()
	r.items.Close()
}

type tee []trace.Sink

func (t tee) Emit(it trace.Item) {
	for _, s := range t {
		s.Emit(it)
	}
}

// emit sends an item at t0+at and returns its conversation.
func (r *rig) emit(at time.Duration, it trace.Item) string {
	r.t.Helper()
	it.TS = t0.Add(at)
	it.ID = trace.NewID(it.TS)
	if it.Trace == "" {
		it.Trace = "me"
	}
	if it.Actor.Kind == "" {
		it.Actor.Kind = trace.ActorRuntime
	}
	r.tr.Emit(it)
	got := r.mem.Items()
	return got[len(got)-1].Conversation
}

func msg(span, source, text string) trace.Item {
	return trace.Item{Span: span, Type: "operator.message", Source: source, Actor: trace.Actor{Kind: trace.ActorOperator},
		Data: map[string]any{"text": text}}
}

func brainItem(typ, thread string, data any) trace.Item {
	return trace.Item{Type: typ, Thread: thread, Span: "s-" + thread, Actor: trace.Actor{Kind: trace.ActorBrain}, Data: data}
}

type row struct {
	origin, source, follows string
	live                    bool
	ended                   sql.NullInt64
	summary                 conversation.Summary
}

func (r *rig) row(id string) row {
	r.t.Helper()
	var x row
	var sum string
	err := r.db.Read().QueryRowContext(context.Background(), `SELECT origin, source, follows, live, ended_at, summary FROM conversations WHERE id = ?`, id).
		Scan(&x.origin, &x.source, &x.follows, &x.live, &x.ended, &sum)
	if err != nil {
		r.t.Fatalf("conversation %s: %v", id, err)
	}
	if err := json.Unmarshal([]byte(sum), &x.summary); err != nil {
		r.t.Fatal(err)
	}
	return x
}

func open(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestTextConversation(t *testing.T) {
	t.Parallel()
	r := newRig(t, open(t))
	m := time.Minute
	c1 := r.emit(0, msg("turn1", "telegram_chat", "remind me to call the bank"))
	if c1 == "" {
		t.Fatal("a message got no conversation")
	}
	for _, it := range []trace.Item{
		{Span: "turn1", Type: "front.turn", Actor: trace.Actor{Kind: trace.ActorFront}},
		{Span: "turn1", Type: "front.output", Actor: trace.Actor{Kind: trace.ActorFront}, Data: map[string]any{"cost_usd": 0.01}},
		{Span: "turn1", Type: "front.block", Actor: trace.Actor{Kind: trace.ActorFront}, Thread: "job1"},
	} {
		if got := r.emit(1, it); got != c1 {
			t.Errorf("%s in %s, want %s", it.Type, got, c1)
		}
	}
	// The brain session the task started inherits it, with all its items.
	for _, it := range []trace.Item{
		brainItem("brain.session", "job1", map[string]any{"origin": "front"}),
		brainItem("brain.wake", "job1", map[string]any{"origin": "front", "text": "remind me"}),
		brainItem("brain.tool_call", "job1", nil),
		brainItem("brain.turn_end", "job1", map[string]any{"result": map[string]any{"cost_usd": 0.05}}),
	} {
		if got := r.emit(2*m, it); got != c1 {
			t.Errorf("%s in %s, want %s", it.Type, got, c1)
		}
	}
	// Its note comes back within the gap: same conversation, and the turn
	// that carries it too.
	if got := r.emit(10*m, trace.Item{Span: "turn2", Type: "brain.note", Thread: "job1", Actor: trace.Actor{Kind: trace.ActorBrain}}); got != c1 {
		t.Errorf("note in %s", got)
	}
	if got := r.emit(10*m, trace.Item{Span: "turn2", Type: "front.turn", Actor: trace.Actor{Kind: trace.ActorFront}}); got != c1 {
		t.Errorf("its turn in %s", got)
	}
	// Another source is another conversation.
	other := r.emit(11*m, msg("turn3", "web_chat", "hi"))
	if other == c1 || other == "" {
		t.Errorf("web chat in %q", other)
	}
	// After the gap the next message starts a new one, and the old one ends.
	c2 := r.emit(50*m, msg("turn4", "telegram_chat", "and the dentist?"))
	if c2 == c1 {
		t.Error("a message after the gap joined the ended conversation")
	}
	// A late note on the old job starts a conversation that follows it.
	late := r.emit(55*m, trace.Item{Span: "turn5", Type: "brain.note", Thread: "job1", Actor: trace.Actor{Kind: trace.ActorBrain}})
	if late == c1 || late == c2 {
		t.Errorf("late note in %s", late)
	}
	r.close()

	first := r.row(c1)
	if first.origin != conversation.OriginOperator || first.source != "telegram_chat" || !first.ended.Valid ||
		!time.UnixMicro(first.ended.Int64).Equal(t0.Add(40*m)) {
		t.Errorf("first conversation %+v", first)
	}
	if s := first.summary; s.First != "remind me to call the bank" || s.Turns != 2 || s.Sessions != 1 || s.Items != 10 || s.CostUSD < 0.0599 || s.CostUSD > 0.0601 {
		t.Errorf("summary %+v", s)
	}
	if web := r.row(other); !web.ended.Valid || !time.UnixMicro(web.ended.Int64).Equal(t0.Add(16*m)) {
		t.Errorf("web chat (5m gap) %+v", web)
	}
	if l := r.row(late); l.follows != c1 || l.origin != conversation.OriginBrain || l.ended.Valid {
		t.Errorf("late conversation %+v", l)
	}
	if r.row(c2).ended.Valid {
		t.Error("the open conversation ended")
	}
	// Its items can be listed.
	got, err := trace.List(t.Context(), r.db, trace.Query{Conversation: c1, Limit: 100})
	if err != nil || len(got) != 10 {
		t.Errorf("items of the first conversation: %d, %v", len(got), err)
	}
}

func TestBrainOrigins(t *testing.T) {
	t.Parallel()
	r := newRig(t, open(t))
	routine := r.emit(0, brainItem("brain.session", "r1", map[string]any{"origin": "routine"}))
	event := r.emit(0, brainItem("brain.session", "e1", map[string]any{"origin": "event"}))
	api := r.emit(0, brainItem("brain.wake", "a1", map[string]any{"origin": "api", "text": "deploy finished"}))
	if r.emit(time.Minute, brainItem("brain.tool_call", "r1", nil)) != routine {
		t.Error("a routine session's tool call left its conversation")
	}
	// Bookkeeping joins its thread's open conversation but starts none: a
	// restart restores every saved session.
	if r.emit(time.Minute, brainItem("brain.restored", "r1", nil)) != routine {
		t.Error("a restored session left its open conversation")
	}
	for _, typ := range []string{"brain.restored", "brain.hold", "brain.end"} {
		if c := r.emit(time.Minute, brainItem(typ, "old", nil)); c != "" {
			t.Errorf("%s started conversation %s", typ, c)
		}
	}
	if r.emit(time.Minute, brainItem("brain.turn", "t9", nil)) == "" {
		t.Error("a turn on a thread without a conversation started none")
	}
	if unrouted := r.emit(0, trace.Item{Type: "brain.unrouted", Actor: trace.Actor{Kind: trace.ActorBrain}}); unrouted != "" {
		t.Errorf("an unrouted wake got %s", unrouted)
	}
	if status := r.emit(0, trace.Item{Type: "operator.status"}); status != "" {
		t.Errorf("a status change got %s", status)
	}
	r.close()
	for id, want := range map[string]string{routine: conversation.OriginBrain, event: conversation.OriginEvent, api: conversation.OriginAPI} {
		if got := r.row(id); got.origin != want {
			t.Errorf("%s: origin %s, want %s", id, got.origin, want)
		}
	}
	if r.row(api).summary.First != "deploy finished" {
		t.Error("an api conversation's summary has no first text")
	}
}

func TestCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, open(t))
	on := trace.Item{Span: "c1", Type: "source.status", Source: "telegram_call", Data: map[string]any{"active": true}}
	call := r.emit(0, on)
	if call == "" {
		t.Fatal("a call got no conversation")
	}
	if got := r.emit(time.Minute, msg("c2", "telegram_call", "are you there")); got != call {
		t.Errorf("a message on the call in %s", got)
	}
	heard := trace.Item{Type: "speech.heard", Source: "telegram_call", Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "voice"}}
	if got := r.emit(time.Minute, heard); got != call {
		t.Errorf("what the call's recognizer heard in %q, want the call", got)
	}
	if got := r.emit(time.Minute, trace.Item{Type: "telegram.message", Source: "telegram_chat"}); got != "" {
		t.Errorf("a runtime item on another source joined %q", got)
	}
	// A call has no quiet gap.
	r.tr.Sweep(t0.Add(3 * time.Hour))
	if got := r.emit(3*time.Hour, msg("c3", "telegram_call", "still here")); got != call {
		t.Errorf("a message hours into the call in %s", got)
	}
	off := trace.Item{Span: "c3", Type: "source.status", Source: "telegram_call", Data: map[string]any{"active": false}}
	if got := r.emit(3*time.Hour+time.Second, off); got != call {
		t.Errorf("the call's end in %s", got)
	}
	next := r.emit(3*time.Hour+2*time.Second, on)
	if next == call {
		t.Error("a new call joined the ended one")
	}
	r.close()
	c := r.row(call)
	if c.origin != conversation.OriginCall || !c.live || !time.UnixMicro(c.ended.Int64).Equal(t0.Add(3*time.Hour+time.Second)) {
		t.Errorf("call %+v", c)
	}
}

func TestRestartAndSweep(t *testing.T) {
	t.Parallel()
	db := open(t)
	r := newRig(t, db)
	c1 := r.emit(0, msg("t1", "telegram_chat", "hello"))
	r.emit(0, trace.Item{Span: "t1", Type: "front.block", Thread: "job", Actor: trace.Actor{Kind: trace.ActorFront}})
	r.emit(0, brainItem("brain.session", "job", map[string]any{"origin": "front"}))
	r.close()

	r2 := newRig(t, db)
	if got := r2.emit(time.Minute, msg("t2", "telegram_chat", "again")); got != c1 {
		t.Errorf("after a restart a message went to %s, want %s", got, c1)
	}
	if got := r2.emit(time.Minute, brainItem("brain.tool_call", "job", nil)); got != c1 {
		t.Errorf("after a restart the thread went to %s, want %s", got, c1)
	}
	// Nothing for an hour: the sweep ends it without a new item.
	r2.tr.Sweep(t0.Add(time.Hour))
	r2.close()
	if c := r2.row(c1); !c.ended.Valid || c.summary.Items != 5 {
		t.Errorf("after the sweep %+v", c)
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	if err := (conversation.Settings{Idle: -time.Second}).Validate(); err == nil {
		t.Error("negative idle accepted")
	}
	if err := (conversation.Settings{Sources: map[string]time.Duration{"x": 0}}).Validate(); err == nil {
		t.Error("zero source idle accepted")
	}
}

// TestConversationsOfTopics: the app's topics have conversations of their own,
// also after a restart.
func TestConversationsOfTopics(t *testing.T) {
	t.Parallel()
	db := open(t)
	r := newRig(t, db)
	in := func(r *rig, at time.Duration, span string, chat int64) string {
		m := msg(span, "ios_client", "hi")
		if chat > 1 {
			m.Data = map[string]any{"text": "hi", "chat": chat}
		}
		return r.emit(at, m)
	}
	quick, seven, eight := in(r, 0, "a", 1), in(r, time.Second, "b", 7), in(r, 2*time.Second, "c", 8)
	if quick == seven || seven == eight || quick == eight {
		t.Fatalf("shared: %s, %s, %s", quick, seven, eight)
	}
	if again := in(r, 3*time.Second, "d", 7); again != seven {
		t.Errorf("%s, want %s", again, seven)
	}
	r.close()
	r = newRig(t, db)
	defer r.close()
	for chat, want := range map[int64]string{1: quick, 7: seven, 8: eight} {
		if got := in(r, time.Minute, "e"+want, chat); got != want {
			t.Errorf("chat %d after a restart: %s, want %s", chat, got, want)
		}
	}
}
