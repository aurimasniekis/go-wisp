package front_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

type memory struct {
	mu        sync.Mutex
	text, rev string
}

func (m *memory) Prompt(context.Context) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.text, m.rev, nil
}

// TestMemory: the memory block comes with a session's first turn and again
// only when it changed.
func TestMemory(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	s := &script{}
	for i := range 4 {
		s.answers = append(s.answers, `<reply to="telegram_chat" re="m`+string(rune('1'+i))+`">Okay.</reply>`)
	}
	mem := &memory{text: "- [Ona](people/ona.md) — Sam's sister <3", rev: "r1"}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: &trace.Mem{}, Memory: mem,
		Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	say := func(text string) string {
		t.Helper()
		if _, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("x", "telegram_chat", text)}}); err != nil {
			t.Fatal(err)
		}
		return s.last()
	}
	if env := say("hi"); !strings.HasPrefix(env, "<memory>\n- [Ona](people/ona.md) — Sam's sister &lt;3\n</memory>\n") {
		t.Errorf("first turn: %s", env)
	}
	if env := say("and?"); strings.Contains(env, "<memory>") {
		t.Errorf("unchanged memory again: %s", env)
	}
	mem.mu.Lock()
	mem.text, mem.rev = "- [Ona](people/ona.md) — Sam's sister, in Kaunas", "r2"
	mem.mu.Unlock()
	if env := say("so?"); !strings.Contains(env, "in Kaunas\n</memory>") {
		t.Errorf("changed memory not sent: %s", env)
	}
	if !strings.Contains(s.last(), "<msg ") {
		t.Error("no message after the memory")
	}
}
