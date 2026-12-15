package brain

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/memory"
)

// Memory is the operator's memory as a session reads it (docs/memory.md).
// *memory.Reader implements it.
type Memory interface {
	// Prompt returns the memory block and the revision it shows.
	Prompt(ctx context.Context) (text, rev string, err error)
	// Read returns one note's file.
	Read(ctx context.Context, path string) (string, error)
	// Search returns up to n notes that share words with q, best first.
	Search(ctx context.Context, q string, n int) ([]memory.Hit, error)
}

// RememberMax bounds one remember call's text.
const RememberMax = 2000

// withMemory puts the memory block before a turn's envelope when the
// memory changed since the session last saw it, or the session has not seen
// it yet. Only the session's own run loop calls it.
func (s *Supervisor) withMemory(ss *session, text string) string {
	if s.cfg.Memory == nil {
		return text
	}
	block, rev, err := s.cfg.Memory.Prompt(s.ctx)
	if err != nil {
		s.cfg.Log.Warn("brain.memory", "thread", ss.thread, "err", err)
		return text
	}
	if rev == ss.memRev {
		return text
	}
	ss.memRev = rev
	if block == "" {
		return text
	}
	return "<memory>\n" + escBody.Replace(block) + "\n</memory>\n" + text
}

func (s *Supervisor) addMemoryTools(srv *mcp.Server, t *tools) {
	add(srv, "memory_search", "Search what you remember about the operator (people, places, preferences, plans) by words; returns the matching notes' paths and descriptions, best first. Read one with memory_read.", t.memorySearch)
	add(srv, "memory_read", "Read one note of what you remember about the operator, by its path (from the <memory> index or memory_search).", t.memoryRead)
	add(srv, "remember", "Ask for something to be remembered about the operator: a lasting fact, preference or plan they told you or a job turned up (\"Their sister Ona's birthday is 3 May\"). Write it as one plain sentence with names and absolute dates. It is kept for the memory's next update, not at once; never secrets.", t.remember)
}

type memorySearchIn struct {
	Words string `json:"words" jsonschema:"what to look for, in plain words"`
}

func (t *tools) memorySearch(ctx context.Context, in memorySearchIn) (any, error) {
	hits, err := t.s.cfg.Memory.Search(ctx, in.Words, 8)
	if err != nil {
		return nil, t.refuse("memory_search", err)
	}
	if len(hits) == 0 {
		return "Nothing remembered about that.", nil
	}
	var b strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&b, "- %s (%s): %s\n", h.Name, h.Path, h.Description)
	}
	return b.String(), nil
}

type memoryReadIn struct {
	Path string `json:"path" jsonschema:"the note's path, such as people/ona.md"`
}

func (t *tools) memoryRead(ctx context.Context, in memoryReadIn) (any, error) {
	text, err := t.s.cfg.Memory.Read(ctx, in.Path)
	if err != nil {
		return nil, t.refuse("memory_read", err)
	}
	return text, nil
}

type rememberIn struct {
	Text string `json:"text" jsonschema:"one plain sentence: the fact, with names and absolute dates"`
}

func (t *tools) remember(_ context.Context, in rememberIn) (any, error) {
	text := strings.TrimSpace(in.Text)
	switch {
	case text == "":
		return nil, t.refuse("remember", errors.New("empty text"))
	case len(text) > RememberMax:
		return nil, t.refuse("remember", fmt.Errorf("%d characters: keep it to one fact, under %d", len(text), RememberMax))
	}
	t.s.mu.Lock()
	t.s.emit(t.ss, memory.RememberType, map[string]any{"text": text})
	t.s.mu.Unlock()
	return "Kept for the memory's next update.", nil
}
