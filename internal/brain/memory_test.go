package brain

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/memory"
)

type fakeMemory struct {
	mu   sync.Mutex
	text string
	rev  string
}

func (m *fakeMemory) set(text, rev string) {
	m.mu.Lock()
	m.text, m.rev = text, rev
	m.mu.Unlock()
}

func (m *fakeMemory) Prompt(context.Context) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.text, m.rev, nil
}

func (m *fakeMemory) Read(_ context.Context, path string) (string, error) {
	if path == "people/ona.md" {
		return "Ona is the operator's sister.", nil
	}
	return "", errors.New("no note")
}

func (m *fakeMemory) Search(_ context.Context, q string, _ int) ([]memory.Hit, error) {
	if strings.Contains(q, "sister") {
		return []memory.Hit{{Path: "people/ona.md", Name: "Ona", Description: "The operator's sister"}}, nil
	}
	return nil, nil
}

// TestMemory: a session sees the memory before its first turn and again
// only when it changed, and has the memory tools; remember is an item.
func TestMemory(t *testing.T) {
	mem := &fakeMemory{text: "- [Ona](people/ona.md) — The operator's sister & co", rev: "r1"}
	r := newRig(t, Config{Memory: mem})
	var got []string
	r.on("sister", func(t *testing.T, n int, text string, call func(string, string, map[string]any) string) {
		got = append(got, call("brain", "memory_search", map[string]any{"words": "my sister"}),
			call("brain", "memory_read", map[string]any{"path": "people/ona.md"}),
			call("brain", "memory_read", map[string]any{"path": "people/tom.md"}),
			call("brain", "remember", map[string]any{"text": "  The operator's sister Ona lives in Kaunas.  "}),
			call("brain", "remember", map[string]any{"text": " "}))
		call("brain", "note", map[string]any{"kind": "tell", "text": "Calling Ona."})
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "call my sister"})
	r.task(t, front.Task{Thread: "J1", Text: "and the sister's address?"})
	mem.set("- [Ona](people/ona.md) — The operator's sister, in Kaunas", "r2")
	r.task(t, front.Task{Thread: "J1", Text: "thanks, sister"})

	r.eng.mu.Lock()
	turns := r.eng.turns["J1"]
	r.eng.mu.Unlock()
	if len(turns) != 3 { // a rescue would be a turn more
		t.Fatalf("%d turns: %q", len(turns), turns)
	}
	if !strings.HasPrefix(turns[0], "<memory>\n- [Ona](people/ona.md) — The operator's sister &amp; co\n</memory>\n<turn ") {
		t.Errorf("first turn: %s", turns[0])
	}
	if strings.Contains(turns[1], "<memory>") {
		t.Errorf("unchanged memory sent again: %s", turns[1])
	}
	if !strings.Contains(turns[2], "in Kaunas\n</memory>") {
		t.Errorf("changed memory not sent: %s", turns[2])
	}
	if len(got) < 5 || !strings.Contains(got[0], "Ona (people/ona.md)") || got[1] != "Ona is the operator's sister." ||
		!strings.HasPrefix(got[2], "ERROR") || !strings.HasPrefix(got[3], "Kept") || !strings.HasPrefix(got[4], "ERROR") {
		t.Errorf("tools: %q", got)
	}
	rem := r.of(memory.RememberType)
	if len(rem) != 3 || rem[0].Thread != "J1" || rem[0].Data.(map[string]any)["text"] != "The operator's sister Ona lives in Kaunas." {
		t.Errorf("remember items: %+v", rem)
	}
}

// TestNoMemory: without memory, no block.
func TestNoMemory(t *testing.T) {
	r := newRig(t, Config{})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "look"})
	r.eng.mu.Lock()
	defer r.eng.mu.Unlock()
	if strings.Contains(strings.Join(r.eng.turns["J1"], ""), "<memory>") {
		t.Error("memory block without memory")
	}
}
