package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

var msgID = regexp.MustCompile(`<msg id="([^"]+)" source="(web_chat|api)"`)

// echo answers each web chat message on web_chat.
type echo struct{}

func (echo) Turn(_ context.Context, prompt string) (front.Answer, error) {
	m := msgID.FindAllStringSubmatch(prompt, -1)
	if len(m) == 0 {
		return front.Answer{Raw: "<nothing/>", SessionID: "s1", Model: "test"}, nil
	}
	last := m[len(m)-1]
	return front.Answer{Raw: fmt.Sprintf(`<reply to=%q re=%q>Hello from the assistant.</reply>`, last[2], last[1]), SessionID: "s1", Model: "test"}, nil
}

func (echo) Close() error { return nil }

// slowClose is a Front session that echoes and, when closing is set, takes
// until release to close.
type slowClose struct {
	echo
	closing, release chan struct{}
}

func (s slowClose) Close() error {
	select {
	case s.closing <- struct{}{}:
	default:
	}
	<-s.release
	return nil
}

// TestChatDuringSetupChange: what is written while a setup change closes the
// old assistants is taken at once and answered once, in order.
func TestChatDuringSetupChange(t *testing.T) {
	var lm *live.Manager
	sess := slowClose{closing: make(chan struct{}, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(sess.release) })
	chat := webchat.New("web")
	items := &trace.Mem{}
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: chat}
		lm.AddGateway(chat)
	})
	t.Cleanup(func() { release(); _ = lm.Close() })
	send := func(text string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.srv.URL+api.Prefix+"/chat/me/messages", strings.NewReader(`{"text":"`+text+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct{ Message webchat.Message }
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("send %q: %d %v", text, res.StatusCode, err)
		}
		time.Sleep(20 * time.Millisecond) // the chat takes them in this order
		return out.Message.ID
	}
	// answered are the messages answered, and problem the gateway's own lines.
	answered := func() (re []string, problem bool) {
		msgs, _ := chat.Messages("me", 0)
		for _, m := range msgs {
			switch m.From {
			case webchat.FromPersona:
				re = append(re, m.Re)
			case webchat.FromSystem:
				problem = true
			}
		}
		return re, problem
	}
	wait := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			re, problem := answered()
			if problem {
				t.Fatal("a message did not reach the assistant")
			}
			if len(re) >= n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("answered %q", re)
			}
		}
	}
	ids := []string{send("one")} // it starts the assistant
	wait(1)
	changed := make(chan struct{})
	go func() {
		defer close(changed)
		lm.Changed(context.Background())
	}()
	select {
	case <-sess.closing:
	case <-time.After(10 * time.Second):
		t.Fatal("the old assistant isn't closed")
	}
	for _, text := range []string{"two", "three", "four"} {
		ids = append(ids, send(text))
	}
	release()
	<-changed
	wait(len(ids))
	time.Sleep(100 * time.Millisecond)
	// The order is the one the Front took them in: the answers are delivered
	// after their turns, so two quick ones can overtake each other.
	var taken []string
	for _, it := range items.Items() {
		if d, _ := it.Data.(map[string]any); it.Type == "operator.message" {
			taken = append(taken, fmt.Sprint(d["id"]))
		}
	}
	if !slices.Equal(taken, ids) {
		t.Errorf("taken %q, want %q", taken, ids)
	}
	re, _ := answered()
	if got, want := slices.Sorted(slices.Values(re)), slices.Sorted(slices.Values(ids)); !slices.Equal(got, want) {
		t.Errorf("answered %q, want each of %q once", re, ids)
	}
}

func TestChat(t *testing.T) {
	var lm *live.Manager
	items := &trace.Mem{}
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return echo{}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })

	if code, _, out := c.do(http.MethodPost, "/chat/nobody/messages", map[string]any{"text": "hi"}); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("an unknown operator: %d %v", code, out)
	}
	code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "  hello  "})
	msg, _ := out["message"].(map[string]any)
	if code != http.StatusOK || msg["text"] != "hello" || msg["from"] != "operator" || msg["id"] == "" {
		t.Fatalf("send: %d %v", code, out)
	}
	sent := msg["id"]
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, _, out = c.do(http.MethodGet, "/chat/me/messages", nil)
		items, _ := out["items"].([]any)
		if len(items) == 2 {
			reply := items[1].(map[string]any)
			if reply["from"] != "persona" || reply["re"] != sent || reply["text"] != "Hello from the assistant." {
				t.Fatalf("reply: %v", reply)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reply: %v", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	first, _ := msg["seq"].(float64)
	_, _, out = c.do(http.MethodGet, fmt.Sprintf("/chat/me/messages?after=%.0f", first), nil)
	if items, _ := out["items"].([]any); len(items) != 1 {
		t.Fatalf("after %.0f: %v", first, out)
	}

	// The API channel, answering after the turn.
	code, _, out = c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "status?", "source": "api", "wait": true})
	replies, _ := out["replies"].([]any)
	if code != http.StatusOK || len(replies) != 1 || replies[0].(map[string]any)["source"] != "api" {
		t.Fatalf("send on api with wait: %d %v", code, out)
	}
	// Both count from when they were sent, not from when the Front got to them.
	when := map[string]string{fmt.Sprint(sent): fmt.Sprint(msg["at"])}
	msg, _ = out["message"].(map[string]any)
	when[fmt.Sprint(msg["id"])] = fmt.Sprint(msg["at"])
	for _, it := range items.Items() {
		if d, _ := it.Data.(map[string]any); it.Type == "operator.message" {
			id := fmt.Sprint(d["id"])
			want, err := time.Parse(time.RFC3339Nano, when[id])
			if got, _ := d["at"].(time.Time); err != nil || !got.Equal(want) {
				t.Errorf("message %s at %v, want %q", id, got, when[id])
			}
			delete(when, id)
		}
	}
	if len(when) != 0 {
		t.Errorf("messages the Front did not get: %v", when)
	}
	_, _, out = c.do(http.MethodGet, "/chat/me/messages?source=api", nil)
	if items, _ := out["items"].([]any); len(items) != 2 {
		t.Fatalf("api messages: %v", out)
	}
	_, _, out = c.do(http.MethodGet, "/chat/me/messages", nil)
	if items, _ := out["items"].([]any); len(items) != 2 {
		t.Fatalf("the web chat got the api's lines: %v", out)
	}
}

// syncBuffer takes the log, written by the turns' goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestChatKey: a message sent again under its key, as after a lost answer, is
// taken once, unless its turn failed with nothing done.
func TestChatKey(t *testing.T) {
	var lm *live.Manager
	items := &trace.Mem{}
	chat := webchat.New("web")
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return stoppable{}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: chat, webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })

	send := func(body map[string]any) (code int, id string, replies []any) {
		t.Helper()
		code, _, out := c.do(http.MethodPost, "/chat/me/messages", body)
		msg, _ := out["message"].(map[string]any)
		id, _ = msg["id"].(string)
		replies, _ = out["replies"].([]any)
		return code, id, replies
	}
	said := func() (n int) {
		msgs, _ := chat.Messages("me", 0)
		for _, m := range msgs {
			if m.From == webchat.FromOperator {
				n++
			}
		}
		return n
	}

	code, first, replies := send(map[string]any{"text": "hello", "key": "k1", "wait": true})
	if code != http.StatusOK || first == "" || len(replies) != 1 {
		t.Fatalf("send: %d %q %v", code, first, replies)
	}
	code, again, replies := send(map[string]any{"text": " hello ", "key": "k1", "wait": true})
	if code != http.StatusOK || again != first || len(replies) != 1 {
		t.Errorf("sent again: %d %q %v, want %q and its reply", code, again, replies, first)
	}
	if code, _, _ := send(map[string]any{"text": "goodbye", "key": "k1"}); code != http.StatusConflict {
		t.Errorf("the key with other text: %d", code)
	}
	if got := said(); got != 1 {
		t.Errorf("%d lines of the operator's, want 1", got)
	}
	turns := 0
	for _, it := range items.Items() {
		if it.Type == "operator.message" {
			turns++
		}
	}
	if turns != 1 {
		t.Errorf("the Front took it %d times", turns)
	}
	// Without a key, or under another, it is a new message.
	for _, body := range []map[string]any{
		{"text": "hello", "wait": true},
		{"text": "hello", "wait": true},
		{"text": "hello", "key": "k2", "wait": true},
	} {
		if code, id, _ := send(body); code != http.StatusOK || id == first {
			t.Errorf("%v: %d %q", body, code, id)
		}
	}
	if got := said(); got != 4 {
		t.Errorf("%d lines of the operator's, want 4", got)
	}

	// The operator's line carries its key, for the page to see that a send
	// whose answer it lost did arrive.
	msgs, _ := chat.Messages("me", 0)
	if line, _ := json.Marshal(msgs[0]); !strings.Contains(string(line), `"key":"k1"`) {
		t.Errorf("the operator's line: %s", line)
	}

	// A stop cuts the turn: the Front keeps the message for after the
	// restart, so the key is kept too.
	lm.Drain()
	_, cut, _ := send(map[string]any{"text": "book a table", "key": "k3"})
	time.Sleep(200 * time.Millisecond) // its turn
	_, retried, _ := send(map[string]any{"text": "book a table", "key": "k3"})
	if cut == "" || retried != cut {
		t.Errorf("a message a stop cut, sent again: %q, then %q", cut, retried)
	}
}

// stoppable is echo whose turn, once ended, fails as claude's does.
type stoppable struct{ echo }

func (s stoppable) Turn(ctx context.Context, prompt string) (front.Answer, error) {
	if err := ctx.Err(); err != nil {
		return front.Answer{}, err
	}
	return s.echo.Turn(ctx, prompt)
}

// halfDone answers with a task and a stray word, and fails when asked again.
type halfDone struct {
	echo
	asked *atomic.Int32
}

func (h halfDone) Turn(_ context.Context, prompt string) (front.Answer, error) {
	if h.asked.Add(1)%2 == 0 {
		return front.Answer{}, errors.New("asked again")
	}
	m := msgID.FindAllStringSubmatch(prompt, -1)
	last := m[len(m)-1]
	return front.Answer{Raw: fmt.Sprintf(`<reply to=%q re=%q>On it.</reply><task re=%q>book a table</task> stray`, last[2], last[1], last[1]), SessionID: "s1", Model: "test"}, nil
}

// TestChatKeyHalfDone: a turn that failed after it started a job is not done
// again when its message is sent again.
func TestChatKeyHalfDone(t *testing.T) {
	var lm *live.Manager
	items := &trace.Mem{}
	asked := &atomic.Int32{}
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return halfDone{asked: asked}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })

	var ids []any
	for range 2 {
		code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "book a table", "key": "k1", "wait": true})
		msg, _ := out["message"].(map[string]any)
		if replies, _ := out["replies"].([]any); code != http.StatusOK || len(replies) == 0 {
			t.Fatalf("send: %d %v", code, out)
		}
		ids = append(ids, msg["id"])
	}
	tasks := 0
	for _, it := range items.Items() {
		if data, _ := it.Data.(map[string]any); it.Type == "front.block" && data["kind"] == front.KindTask {
			tasks++
		}
	}
	if ids[0] != ids[1] || tasks != 1 {
		t.Errorf("sent again: messages %v, %d tasks, want one of each", ids, tasks)
	}
}

// silent is a session whose turns are cut for silence after claude reported
// a retry: the failure has the service as its cause and wraps a cancellation.
type silent struct{ echo }

func (silent) Turn(context.Context, string) (front.Answer, error) {
	return front.Answer{}, &claudefail.Error{Cause: claudefail.Service, Err: fmt.Errorf("turn: %w", context.Canceled)}
}

// TestChatKeySilent: a silent turn is no stop. The operator is told to ask
// again, so sent again under its key the message is taken again.
func TestChatKeySilent(t *testing.T) {
	var lm *live.Manager
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: &trace.Mem{}, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return silent{}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })

	const told = "I didn't do that: Claude's service is overloaded or can't be reached. Please ask me again in a few minutes."
	var ids []any
	for range 2 {
		code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "book a table", "key": "k1", "wait": true})
		msg, _ := out["message"].(map[string]any)
		replies, _ := out["replies"].([]any)
		if code != http.StatusOK || len(replies) != 1 || replies[0].(map[string]any)["text"] != told {
			t.Fatalf("send: %d %v", code, out)
		}
		ids = append(ids, msg["id"])
	}
	if ids[0] == ids[1] {
		t.Errorf("a silent turn's message sent again was not taken: %v", ids)
	}
}

// failing is a session whose turns fail.
type failing struct{ echo }

func (failing) Turn(context.Context, string) (front.Answer, error) {
	return front.Answer{}, errors.New("RAW-ACCOUNT-TEXT")
}

// TestChatFailedTurn: the persona's line is all the operator gets, and no
// error text, whether the Front could say it or not.
func TestChatFailedTurn(t *testing.T) {
	var lm *live.Manager
	var logged syncBuffer
	items := &trace.Mem{}
	c := newServerWith(t, func(d *api.Deps) {
		d.Log = slog.New(slog.NewTextHandler(&logged, nil))
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return failing{}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })

	ask := func(source, from, text string) {
		t.Helper()
		code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "book a table", "source": source, "wait": true})
		replies, _ := out["replies"].([]any)
		if code != http.StatusOK || len(replies) != 1 {
			t.Fatalf("%s: %d %v", source, code, out)
		}
		if r := replies[0].(map[string]any); r["from"] != from || r["text"] != text {
			t.Errorf("%s: %v", source, r)
		}
	}
	for _, source := range []string{webchat.Source, webchat.APISource} {
		ask(source, "persona", "I didn't do that: something went wrong. Please ask me again.")
	}
	// Nothing was done, so sent again under its key it is taken again.
	var ids []any
	for range 2 {
		_, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "book a table", "key": "k1", "wait": true})
		msg, _ := out["message"].(map[string]any)
		ids = append(ids, msg["id"])
	}
	if ids[0] == ids[1] {
		t.Errorf("a failed message sent again was not taken: %v", ids)
	}
	// A turn a stop ended before it began is the Front's all the same: it is
	// answered after the restart, so it is not to be sent again.
	lm.Drain()
	for _, source := range []string{webchat.Source, webchat.APISource} {
		code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "book a table", "source": source, "wait": true})
		if code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d %v", source, code, out)
		}
	}
}

// TestChatNotTaken: a message no turn took says so, and the iOS app shows it as
// not taken, by its item.
func TestChatNotTaken(t *testing.T) {
	var lm *live.Manager
	items := &trace.Mem{}
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return echo{}, nil }
			o.State, o.Volume, o.Brain = nil, "", false
			// The Front refuses a message on a source it doesn't have.
			sd.Catalog.Sources = slices.DeleteFunc(slices.Clone(sd.Catalog.Sources), func(s front.Source) bool { return s.ID == webchat.APISource })
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.APISource: webchat.New("api")}
		lm.AddGateway(d.Chats[webchat.APISource])
	})
	t.Cleanup(func() { _ = lm.Close() })
	code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "book a table", "source": "api", "wait": true})
	replies, _ := out["replies"].([]any)
	if code != http.StatusOK || len(replies) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	if r := replies[0].(map[string]any); r["from"] != "system" || r["text"] != "That did not reach the assistant." {
		t.Errorf("%v", r)
	}
	var untaken []string
	for _, it := range items.Items() {
		if it.Type == front.ItemUntaken {
			d := it.Data.(map[string]any)
			untaken = append(untaken, it.Source+": "+d["text"].(string)+": "+d["line"].(string))
		}
	}
	if !slices.Equal(untaken, []string{"api: book a table: That did not reach the assistant."}) {
		t.Errorf("not taken: %q", untaken)
	}
}

func TestChatOff(t *testing.T) {
	c := newServer(t)
	if code, _, _ := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "hi"}); code != http.StatusServiceUnavailable {
		t.Fatalf("send without a chat: %d", code)
	}
}

// TestChatByOther: what an account not linked to the operator writes in their
// chat is marked as somebody else's, an admin's too.
func TestChatByOther(t *testing.T) {
	var lm *live.Manager
	items := &trace.Mem{}
	c := newServerWith(t, func(d *api.Deps) {
		lm = live.New(live.Config{DB: d.DB, Items: items, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return echo{}, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
		for _, g := range d.Chats {
			lm.AddGateway(g)
		}
	})
	t.Cleanup(func() { _ = lm.Close() })
	for _, tc := range []struct {
		name, role string
		linked     []string
		byOther    bool
	}{
		{"an admin", "admin", nil, true},
		{"another operator's admin", "admin", []string{"other"}, true},
		{"the operator's admin", "admin", []string{"me"}, false},
		{"the operator", "operator", []string{"me"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			acc, err := c.sign.Accounts.Create(ctx, "olive", "Olive", "")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.sign.Accounts.Delete(context.WithoutCancel(ctx), acc.ID) }()
			if err := c.sign.Accounts.SetAccess(ctx, acc.ID, tc.role, tc.linked); err != nil {
				t.Fatal(err)
			}
			if err := c.sign.Grants(ctx); err != nil {
				t.Fatal(err)
			}
			o := *c
			if o.token, err = c.sign.IssueToken(ctx, acc.ID, "olive", nil, 0); err != nil {
				t.Fatal(err)
			}
			code, _, out := o.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": tc.name, "wait": true})
			if code != http.StatusOK {
				t.Fatalf("send: %d %v", code, out)
			}
			found := false
			for _, it := range items.Items() {
				raw, _ := json.Marshal(it.Data)
				if it.Type != "operator.message" || !strings.Contains(string(raw), `"text":"`+tc.name+`"`) {
					continue
				}
				found = true
				if got := strings.Contains(string(raw), `"by_other":true`); got != tc.byOther {
					t.Errorf("by_other = %v: %s", got, raw)
				}
			}
			if !found {
				t.Error("no message")
			}
		})
	}
}
