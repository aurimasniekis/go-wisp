package pulsefeed

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-pulse/pkg/pulse/envelope"

	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

const secret = "the secret words"

type fileRef struct{ ID, Name string }

type note struct {
	Kind, Urgency, Via, Text string
	Files                    []fileRef
}

// TestFromItem: wisp's items become evt.wisp events carrying metadata,
// never what was said.
func TestFromItem(t *testing.T) {
	base := trace.Item{ID: "i1", Trace: "me", Conversation: "c1", Thread: "th1"}
	with := func(typ string, data any) trace.Item { it := base; it.Type, it.Data = typ, data; return it }
	cases := []struct {
		it      trace.Item
		subject string
		want    map[string]any
	}{
		{with("operator.message", map[string]any{"text": secret + "\n[photo f-abc123: cat.jpg, 2 KB]"}), "evt.wisp.message.received",
			map[string]any{"chars": float64(len(secret) + 1), "files": float64(1)}},
		{with("front.block", map[string]any{"kind": "send", "target": "telegram_chat", "text": secret, "bubble": secret, "files": []fileRef{{"f-1", "a"}}}),
			"evt.wisp.message.sent", map[string]any{"kind": "send", "target": "telegram_chat", "files": float64(1)}},
		{with("front.block", map[string]any{"kind": "task", "text": secret}), "evt.wisp.task.created", map[string]any{}},
		{with("brain.session", map[string]any{"purpose": secret, "prompt": secret, "origin": "routine", "routine": "r1", "model": "m"}),
			"evt.wisp.session.started", map[string]any{"origin": "routine", "routine": "r1", "model": "m"}},
		{with("brain.end", map[string]any{"summary": secret, "turns": 3, "cost_usd": 0.5}), "evt.wisp.session.finished", map[string]any{"turns": float64(3), "cost_usd": 0.5}},
		{with("brain.note", note{Kind: "tell", Urgency: "high", Text: secret, Files: []fileRef{{"f-1", "a"}}}), "evt.wisp.note.created",
			map[string]any{"kind": "tell", "urgency": "high", "files": float64(1)}},
		{with("brain.worker", map[string]any{"event": "started", "worker": "w1", "goal": secret, "phase": "running"}),
			"evt.wisp.worker.started", map[string]any{"worker": "w1", "phase": "running"}},
		{with("brain.tool_call", map[string]any{"name": "orbit__find_items", "input": secret, "output": secret}), "evt.wisp.tool.called", map[string]any{"name": "orbit__find_items"}},
		{with("brain.ask_end", map[string]any{"outcome": "answered", "question": secret, "answer": secret}), "evt.wisp.ask.ended", map[string]any{"outcome": "answered"}},
		{with("telegram.call", map[string]any{"state": "Ended", "call": "k1", "direction": "in"}), "evt.wisp.call.ended", map[string]any{"call": "k1", "direction": "in"}},
		{with("brain.problem", map[string]any{"error": secret}), "evt.wisp.problem.reported", map[string]any{"area": "brain"}},
	}
	for _, c := range cases {
		o, ok := FromItem(c.it)
		if !ok || o.Subject != c.subject {
			t.Errorf("%s: %q %v, want %s", c.it.Type, o.Subject, ok, c.subject)
			continue
		}
		if err := envelope.ValidateSubject(o.Subject); err != nil {
			t.Error(err)
		}
		if o.Type != strings.TrimPrefix(c.subject, "evt.")+".v1" {
			t.Errorf("%s: type %s", c.it.Type, o.Type)
		}
		b, _ := json.Marshal(o.Data)
		if strings.Contains(string(b), "secret") {
			t.Errorf("%s leaks what was said: %s", c.it.Type, b)
		}
		var got map[string]any
		_ = json.Unmarshal(b, &got)
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: %s = %v, want %v (%s)", c.it.Type, k, got[k], v, b)
			}
		}
		if got["operator"] != "me" || got["conversation"] != "c1" || got["thread"] != "th1" {
			t.Errorf("%s: ids %s", c.it.Type, b)
		}
	}
	for _, typ := range []string{"front.turn", "front.thinking", "brain.thinking", "front.output.x", "speech.heard"} {
		if _, ok := FromItem(with(typ, map[string]any{"text": secret})); ok {
			t.Errorf("%s published", typ)
		}
	}
	if _, ok := FromItem(with("brain.worker", map[string]any{"event": "working", "worker": "w1"})); ok {
		t.Error("a worker that works again published")
	}
	if _, ok := FromItem(with("front.block", map[string]any{"kind": "none", "why": secret})); ok {
		t.Error("a none block published")
	}
}

func TestFromConversation(t *testing.T) {
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	c := conversation.Change{ID: "c1", Operator: "me", Origin: "operator", Source: "telegram_chat", Started: at, Last: at.Add(time.Minute),
		Ended: true, Summary: conversation.Summary{First: secret, Items: 9, Turns: 2}}
	o := FromConversation(c)
	b, _ := json.Marshal(o.Data)
	if o.Subject != "evt.wisp.conversation.ended" || strings.Contains(string(b), "secret") || !strings.Contains(string(b), `"turns":2`) {
		t.Errorf("%s %s", o.Subject, b)
	}
	c.Ended = false
	if o := FromConversation(c); o.Subject != "evt.wisp.conversation.started" || o.Data["turns"] != nil {
		t.Errorf("%+v", o)
	}
}
