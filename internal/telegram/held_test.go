package telegram

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// unresolved is a gateway whose operators' accounts are not found yet.
func unresolved(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{client: &fakeClient{account: wispUser}, calls: &fakeCalls{}, a: &assistants{}}
	f.g = NewGateway(GatewayConfig{Client: f.client, Calls: f.calls, Assistants: f.a})
	f.a.g = f.g
	t.Cleanup(f.g.Close)
	return f
}

func (f *fixture) resolve(t *testing.T) {
	t.Helper()
	if err := f.g.Resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) texts() []string {
	var out []string
	for _, m := range f.a.messages() {
		out = append(out, m.Text)
	}
	return out
}

// noContent fails when an item holds any of the words.
func (f *fixture) noContent(t *testing.T, words string) {
	t.Helper()
	f.a.mu.Lock()
	defer f.a.mu.Unlock()
	for _, it := range f.a.items {
		if s := fmt.Sprint(it.Data); strings.Contains(s, words) {
			t.Errorf("%s keeps %q", it.Type, s)
		}
	}
}

// What reaches the gateway before it has found the accounts waits for them,
// and is taken in order; a stranger's is ignored all the same.
func TestMessageBeforeResolve(t *testing.T) {
	f := unresolved(t)
	f.g.Handle(t.Context(), textMessage(11, samUser, "are you there?"))
	f.g.Handle(t.Context(), textMessage(12, stranger, "buy now"))
	f.g.Handle(t.Context(), textMessage(13, samUser, "hello?"))
	if items := f.a.itemsOf("telegram.ignored"); len(items) != 0 || len(f.a.messages()) != 0 {
		t.Fatalf("before the accounts: ignored %+v, messages %+v", items, f.a.messages())
	}
	f.resolve(t)
	eventually(t, "both", func() bool { return len(f.a.messages()) == 2 })
	if got := f.texts(); !slices.Equal(got, []string{"are you there?", "hello?"}) {
		t.Errorf("messages %q", got)
	}
	if ig := f.a.itemsOf("telegram.ignored"); len(ig) != 1 || data(ig[0])["user"] != stranger || data(ig[0])["why"] != "not an operator" {
		t.Errorf("ignored %+v", ig)
	}
	f.noContent(t, "buy now")
	if s := f.client.snapshot().sent; len(s) != 0 {
		t.Errorf("sent %q", s)
	}
}

// What is let go before the accounts are found leaves a trace without its
// content, and an operator is told once their account is.
func TestHeldLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		hold time.Duration
		max  int
		// ignored are let go before the Resolve, taken are not.
		ignored, taken int
	}{
		{"time", 20 * time.Millisecond, 10, 3, 0},
		{"number", time.Minute, 1, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hold, held := holdFor, maxHeld
			holdFor, maxHeld = tc.hold, tc.max
			t.Cleanup(func() { holdFor, maxHeld = hold, held })
			f := unresolved(t)
			for i, from := range []int64{samUser, samUser, stranger} {
				f.g.Handle(t.Context(), textMessage(int64(11+i), from, "secret words"))
			}
			eventually(t, "let go", func() bool { return len(f.a.itemsOf("telegram.ignored")) == tc.ignored })
			f.noContent(t, "secret words")
			f.resolve(t)
			eventually(t, "the line", func() bool { return len(f.client.snapshot().sent) == 1 })
			eventually(t, "what was held", func() bool { return len(f.a.messages()) == tc.taken })
			f.resolve(t)
			time.Sleep(50 * time.Millisecond)
			if s := f.client.snapshot().sent; !slices.Equal(s, []string{missedLine}) {
				t.Errorf("sent %q", s)
			}
		})
	}
}

// A gateway closed before it found the accounts records what it held, and the
// one that replaces it tells the operator.
func TestHeldAtClose(t *testing.T) {
	f := unresolved(t)
	f.g.Handle(t.Context(), textMessage(11, samUser, "secret words"))
	f.g.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStatePending"}))
	f.g.Close()
	if ig := f.a.itemsOf("telegram.ignored"); len(ig) != 1 || data(ig[0])["message"] != int64(11) {
		t.Fatalf("ignored %+v", ig)
	}
	f.noContent(t, "secret words")
	f.reload(t, nil, nil)
	eventually(t, "the line", func() bool { return len(f.client.snapshot().sent) == 1 })
}

// A message nobody can take is answered with one line for a burst of them.
func TestNoAssistant(t *testing.T) {
	f := newGateway(t, nil)
	f.a.fail = apperr.New(apperr.CodeNotFound, "no live assistant")
	for i := range 3 {
		f.g.Handle(t.Context(), textMessage(int64(11+i), samUser, "hello"))
	}
	eventually(t, "all done", func() bool { return len(f.done()) == 3 })
	if s := f.client.snapshot().sent; !slices.Equal(s, []string{excuseLine}) {
		t.Errorf("sent %q", s)
	}
}

// The line covers what was written before it went out: one who sends again,
// as it asks, is answered again.
func TestExcuseSentAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		again map[string]any // the second message, sent 40 s after the line
	}{
		{"a text", map[string]any{"@type": "messageText", "text": map[string]any{"text": "hello again"}}},
		// Spoken since before the line, sent after it.
		{"a voice note", map[string]any{"@type": "messageVoiceNote", "voice_note": map[string]any{"duration": 60, "voice": map[string]any{"id": 9}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := unresolved(t)
			var later atomic.Int64
			start := time.Now().Truncate(time.Second)
			f.g.cfg.Now = func() time.Time { return start.Add(time.Duration(later.Load())) }
			f.g.cfg.Voice = voiceFor(t, both(), &speechtest.Synthesizer{}, nil)
			tone, err := oggopus.Encode(audio.PCM{Rate: 48000, Samples: make([]int16, 4800)})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "voice.oga")
			if err := os.WriteFile(path, tone, 0o600); err != nil {
				t.Fatal(err)
			}
			f.client.files = map[int32]string{9: path}
			providers.mu.Lock()
			providers.heard = "hello again"
			providers.mu.Unlock()
			f.resolve(t)
			f.a.mu.Lock()
			f.a.fail = apperr.New(apperr.CodeNotFound, "no live assistant")
			f.a.mu.Unlock()
			f.g.Handle(t.Context(), sentAt(11, start, map[string]any{"@type": "messageText", "text": map[string]any{"text": "hello"}}))
			eventually(t, "the first", func() bool { return len(f.done()) == 1 })
			later.Store(int64(40 * time.Second))
			f.g.Handle(t.Context(), sentAt(12, start.Add(40*time.Second), tc.again))
			eventually(t, "the second", func() bool { return len(f.done()) == 2 })
			if s := f.client.snapshot().sent; !slices.Equal(s, []string{excuseLine, excuseLine}) {
				t.Errorf("sent %q", s)
			}
		})
	}
}

// What is never taken, of a group or wisp's own, is not held: it can't use up
// what is held for an operator.
func TestOnlyPrivateHeld(t *testing.T) {
	f := unresolved(t)
	group := func(id int64, chat, from int64, outgoing bool) td.Update {
		return update("updateNewMessage", map[string]any{"message": map[string]any{"id": id, "chat_id": chat, "is_outgoing": outgoing,
			"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": from},
			"content":   map[string]any{"@type": "messageText", "text": map[string]any{"text": "noise"}}}})
	}
	for i := range int64(maxHeld) {
		if i%2 == 0 {
			f.g.Handle(t.Context(), group(100+i, -100, stranger, false))
		} else {
			f.g.Handle(t.Context(), group(100+i, samUser, wispUser, true))
		}
	}
	f.g.Handle(t.Context(), textMessage(11, samUser, "are you there?"))
	f.resolve(t)
	eventually(t, "the message", func() bool { return len(f.a.messages()) == 1 })
	if items := f.a.itemsOf("telegram.ignored"); len(items) != 0 {
		t.Errorf("ignored %d", len(items))
	}
}

// One stranger can't push out what an operator wrote, and what is held for one
// operator is all taken.
func TestHeldPerSender(t *testing.T) {
	f := unresolved(t)
	for i := range int64(maxHeld + 1) {
		f.g.Handle(t.Context(), textMessage(100+i, stranger, "buy now"))
	}
	for i := range int64(maxHeldSender + 1) {
		f.g.Handle(t.Context(), textMessage(5000+i, samUser, "hello"))
	}
	f.resolve(t)
	eventually(t, "the operator's", func() bool { return len(f.a.messages()) == maxHeldSender })
	eventually(t, "the line", func() bool { return slices.Equal(f.client.snapshot().sent, []string{missedLine}) })
}

// Once every account is found, the strangers whose messages were let go are
// forgotten, and their messages' ids are not recorded.
func TestMissedForgotten(t *testing.T) {
	held := maxHeld
	maxHeld = 1
	t.Cleanup(func() { maxHeld = held })
	f := unresolved(t)
	f.g.Handle(t.Context(), textMessage(11, samUser, "hello"))
	f.g.Handle(t.Context(), textMessage(12, stranger, "buy now"))
	f.resolve(t)
	if f.g.cfg.claims.missedBy(stranger) {
		t.Error("a stranger is still remembered")
	}
	f.g.Handle(t.Context(), textMessage(13, stranger, "buy now"))
	ig := f.a.itemsOf("telegram.ignored")
	if len(ig) != 2 || data(ig[0])["message"] != int64(12) {
		t.Fatalf("ignored %+v", ig)
	}
	if id, ok := data(ig[1])["message"]; ok {
		t.Errorf("a stranger's message id %v", id)
	}
}

func (f *fixture) done() []trace.Item {
	return slices.DeleteFunc(f.a.itemsOf("gateway.inbox"), func(it trace.Item) bool { return data(it)["done"] != true })
}

// When the line can't be sent the message stays open, without going round, and
// the next look takes it.
func TestNobodyTold(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *fixture) // what keeps it from being taken
		voice bool
	}{
		{"no assistant", func(f *fixture) { f.a.fail = apperr.New(apperr.CodeNotFound, "no live assistant") }, false},
		{"a voice note can't be heard", func(*fixture) {}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateway(t, nil)
			time.Sleep(100 * time.Millisecond) // the first look is over
			m := message(61, map[string]any{"@type": "messageText", "text": map[string]any{"text": "hello"}})
			if tc.voice {
				m = message(61, map[string]any{"@type": "messageVoiceNote", "voice_note": map[string]any{"duration": 1}})
			}
			f.client.mu.Lock()
			f.client.history, f.client.refuse = map[int64]td.Update{61: m}, &td.Error{Code: 429, Message: "Too Many Requests"}
			f.client.mu.Unlock()
			f.a.mu.Lock()
			tc.setup(f)
			f.a.mu.Unlock()
			f.g.Handle(t.Context(), m)
			eventually(t, "the failed send", func() bool {
				return slices.ContainsFunc(f.a.itemsOf("telegram.problem"), func(it trace.Item) bool { return data(it)["what"] == "send" })
			})
			time.Sleep(lookAfter + 100*time.Millisecond)
			if n := len(f.a.itemsOf("gateway.inbox")); n != 1 {
				t.Fatalf("%d inbox items: done, or tried again at once", n)
			}
			f.client.mu.Lock()
			f.client.refuse = nil
			f.client.mu.Unlock()
			f.resolve(t)
			eventually(t, "done", func() bool { return len(f.done()) == 1 })
			if s := f.client.snapshot().sent; len(s) != 1 {
				t.Errorf("sent %q", s)
			}
		})
	}
}

// An operator whose assistant failed to start is not a stranger, and their
// call is declined.
func TestAssistantDown(t *testing.T) {
	f := unresolved(t)
	f.a.down = true
	f.resolve(t)
	f.g.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStatePending"}))
	if c := f.client.snapshot(); len(c.discarded) != 1 || len(c.accepted) != 0 {
		t.Errorf("discarded %v, accepted %v", c.discarded, c.accepted)
	}
	if ig := f.a.itemsOf("telegram.ignored"); len(ig) != 0 {
		t.Errorf("ignored %+v", ig)
	}
}
