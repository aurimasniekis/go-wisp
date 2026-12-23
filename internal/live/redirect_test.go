package live_test

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brainstate"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

// noting is a brain engine whose every turn tells the operator text.
type noting struct {
	t    *testing.T
	text string
}

func (e noting) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	server := spec.Servers["brain"]
	if server == nil { // the advisor
		return &notingConv{e: e}, nil
	}
	st, ct := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		return nil, err
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	return &notingConv{e: e, cs: cs}, nil
}

type notingConv struct {
	e  noting
	cs *mcp.ClientSession
}

func (c *notingConv) Turn(ctx context.Context, _ string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	if c.cs != nil {
		r, err := c.cs.CallTool(ctx, &mcp.CallToolParams{Name: "note", Arguments: map[string]any{"kind": "tell", "text": c.e.text}})
		if err != nil || r.IsError {
			c.e.t.Errorf("note: %v %+v", err, r)
		}
	}
	return brain.TurnResult{SessionID: "c1"}, nil
}

func (c *notingConv) Close() error {
	if c.cs != nil {
		return c.cs.Close()
	}
	return nil
}

var noteID = regexp.MustCompile(`<note id="(n\d+)"`)

// telling is a Front that passes each note to target, as kind, and hands a
// message to the brain.
type telling struct {
	kind, target, text string
}

func (s telling) Turn(_ context.Context, env string) (front.Answer, error) {
	raw := `<reply to="web_chat" re="m1">On it.</reply><task re="m1">count the boxes</task>`
	if m := noteID.FindStringSubmatch(env); m != nil {
		raw = "<" + s.kind + ` to="` + s.target + `" re="` + m[1] + `">` + s.text + "</" + s.kind + ">"
	}
	return front.Answer{Raw: raw, SessionID: "s1", Model: "test"}, nil
}

func (telling) Close() error { return nil }

// telegramOff is a manager whose Telegram channel has no account, and the web
// chat what it can't carry goes to.
func telegramOff(t *testing.T, db *store.DB, eng brain.Engine, sess front.Session) (*live.Manager, *webchat.Gateway, func()) {
	t.Helper()
	items := trace.NewDBSink(db, nil)
	web := webchat.New("web")
	if err := live.Restore(t.Context(), db, web, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	m := live.New(live.Config{DB: db, Items: items, Lookup: apiKey, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
		o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
			return eng, func() error { return nil }, nil
		}
		return assistant.Start(ctx, d, o)
	}})
	m.AddGateway(web)
	m.AddGateway(&live.Fallback{Of: "telegram", Calls: []string{"telegram_call", "telegram_video_call"}, Web: web, Record: m.Emit})
	var stopped sync.Once
	stop := func() {
		stopped.Do(func() {
			if err := m.Close(); err != nil {
				t.Error(err)
			}
			items.Close()
		})
	}
	t.Cleanup(stop)
	return m, web, stop
}

// redirects are the web chat's messages that were meant for Telegram.
func redirects(web *webchat.Gateway) (out []webchat.Message) {
	msgs, _ := web.Messages("me", 0)
	for _, m := range msgs {
		if m.For == "telegram" {
			out = append(out, m)
		}
	}
	return out
}

// once checks the result is in the web chat a single time, now and after a
// restart.
func once(t *testing.T, db *store.DB, stop func(), web *webchat.Gateway, text string) {
	t.Helper()
	waitFor(t, "the result in the web chat", func() bool { return len(redirects(web)) > 0 })
	time.Sleep(300 * time.Millisecond)
	first := redirects(web)
	if len(first) != 1 || first[0].Text != text || first[0].From != webchat.FromPersona {
		t.Fatalf("web chat: %+v", first)
	}
	stop()
	for range 2 {
		m, web, stop := telegramOff(t, db, noting{t, "again"}, telling{"send", "telegram_chat", "Again."})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		got := redirects(web)
		if len(got) != 1 || got[0].ID != first[0].ID || got[0].Text != text || !got[0].At.Equal(first[0].At.Truncate(time.Millisecond)) {
			t.Errorf("after a restart: %+v, want %+v", got, first)
		}
		stop()
	}
}

// reminderDB has a reminder that fell due while wisp was down.
func reminderDB(t *testing.T) *store.DB {
	t.Helper()
	db := startDB(t, "me")
	due := time.Now().Add(-time.Minute)
	if err := brainstate.New(db, "me").Save(t.Context(), []brain.SessionView{{Thread: "r1", Purpose: "a reminder",
		State: brain.StateIdle, Started: due.Add(-time.Hour), Timers: []brain.Timer{{ID: "t1", At: due, Note: "water the plants"}}}}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestReminderWithoutGateway(t *testing.T) {
	for _, c := range []struct{ name, kind, target string }{
		{"chat", "send", "telegram_chat"},
		{"voice note", "send", "telegram_voice"},
		// A call can't be made: its text takes the companion's way.
		{"call", "call", "telegram_call"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := reminderDB(t)
			m, web, stop := telegramOff(t, db, noting{t, "Water the plants."}, telling{c.kind, c.target, "Water the plants."})
			if err := m.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			once(t, db, stop, web, "Water the plants.")
		})
	}
}

func TestJobWithoutGateway(t *testing.T) {
	db := startDB(t, "me")
	m, web, stop := telegramOff(t, db, noting{t, "There are 12."}, telling{"send", "telegram_chat", "There are 12 boxes."})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Message(t.Context(), "me", front.Msg{ID: "w-1", Source: "web_chat", Text: "count the boxes, tell me on Telegram"}); err != nil {
		t.Fatal(err)
	}
	once(t, db, stop, web, "There are 12 boxes.")
}

// What a restart cut waits for a channel that is still connecting.
func TestResumeWaitsForConnecting(t *testing.T) {
	db := startDB(t, "me")
	at := time.Now().Add(-time.Minute)
	if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: "operator.message",
		Source: "telegram_chat", Data: map[string]any{"id": "tg-1", "text": "cut by the restart"}}); err != nil {
		t.Fatal(err)
	}
	sess := &script{answers: []string{`<reply to="telegram_chat" re="m1">Here.</reply>`}}
	var pending atomic.Bool
	pending.Store(true)
	g := &gateway{}
	m := live.New(live.Config{DB: db, Lookup: apiKey, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
			return noting{t, "unused"}, func() error { return nil }, nil
		}
		return realStart(sess)(ctx, d, o)
	}})
	defer m.Close()
	m.AddGateway(&live.Fallback{Of: "telegram", Web: webchat.New("web"), Record: m.Emit, Pending: pending.Load,
		Account: func(string) (live.Gateway, bool) {
			return g, !pending.Load()
		}})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := sess.given("cut by the restart"); n != 0 {
		t.Fatalf("given %d times while connecting", n)
	}
	pending.Store(false)
	waitFor(t, "the answer", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.got) == 1 && strings.Contains(g.got[0].Text, "Here.")
	})
}

// remembering is telling that keeps what the Front was given.
type remembering struct {
	telling
	mu   sync.Mutex
	envs []string
}

func (s *remembering) Turn(ctx context.Context, env string) (front.Answer, error) {
	s.mu.Lock()
	s.envs = append(s.envs, env)
	s.mu.Unlock()
	return s.telling.Turn(ctx, env)
}

// TestFrontHearsWhereItArrived: the Front's next turn says that its message for
// Telegram went to the web chat.
func TestFrontHearsWhereItArrived(t *testing.T) {
	db := startDB(t, "me")
	sess := &remembering{telling: telling{"send", "telegram_chat", "There are 12 boxes."}}
	m, web, _ := telegramOff(t, db, noting{t, "There are 12."}, sess)
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ask := func(id string) {
		t.Helper()
		if _, err := m.Message(t.Context(), "me", front.Msg{ID: id, Source: "web_chat", Text: "message " + id}); err != nil {
			t.Fatal(err)
		}
	}
	ask("w-1")
	waitFor(t, "the result in the web chat", func() bool { return len(redirects(web)) == 1 })
	// The redirect tells the Front after it has shown the message.
	waitFor(t, "the line", func() bool {
		ask(trace.NewID(time.Now()))
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return strings.Contains(strings.Join(sess.envs, ""), "<arrived ")
	})
	sess.mu.Lock()
	defer sess.mu.Unlock()
	all := strings.Join(sess.envs, "")
	if want := `<arrived source="web_chat" instead_of="telegram_chat">There are 12 boxes.</arrived>`; !strings.Contains(all, want) {
		t.Errorf("the Front got %q", sess.envs)
	}
	if strings.Contains(all, `instead_of="web_chat"`) {
		t.Errorf("told of a reply that arrived where it was sent: %q", sess.envs)
	}
}
