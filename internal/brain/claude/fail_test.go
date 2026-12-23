package claude_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brain/claude"
)

// engineWith is an engine whose claude plays script.
func engineWith(t *testing.T, script headlesstest.Script) (*claude.Engine, *headlesstest.Fake) {
	t.Helper()
	fake, err := headlesstest.New(script)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.Close() })
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return claude.New(claude.Config{WorkRoot: root, Options: []headless.Option{headless.WithBinary(fake.Path())}}), fake
}

// TestStartWithTheConversationGone: a start that can't resume is tried once
// more without the conversation, however claude says so.
func TestStartWithTheConversationGone(t *testing.T) {
	t.Parallel()
	const msg = "No conversation found with session ID: " + sid
	for name, script := range map[string]headlesstest.Script{
		"stderr": {headlesstest.Stderr(msg + "\n"), headlesstest.Exit(1)},
		"error result": {headlesstest.Emit(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["` + msg + `"],"session_id":"` + sid + `"}`),
			headlesstest.Exit(1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng, fake := engineWith(t, script)
			// The fake says the same without --resume, so this start fails too.
			if _, err := eng.Start(t.Context(), brain.StartSpec{Thread: "J1", Resume: sid}); err == nil {
				t.Fatal("started")
			}
			calls, err := fake.Calls()
			if err != nil || len(calls) != 2 {
				t.Fatalf("calls = %d %v, want 2", len(calls), err)
			}
			for i, want := range []bool{true, false} {
				if got := strings.Contains(strings.Join(calls[i].Args, " "), "--resume"); got != want {
					t.Errorf("start %d resumes: %v", i, got)
				}
			}
		})
	}
}

// TestKilledTurnNamesTheMemoryLimit: exit status 137 says its likely cause.
func TestKilledTurnNamesTheMemoryLimit(t *testing.T) {
	t.Parallel()
	eng, _ := engineWith(t, headlesstest.Script{headlesstest.Handshake(), headlesstest.Expect("user"), headlesstest.Exit(137)})
	conv, err := eng.Start(t.Context(), brain.StartSpec{Thread: "J1"})
	if err != nil {
		t.Fatal(err)
	}
	defer conv.Close()
	_, err = conv.Turn(t.Context(), "<turn/>", nil)
	if err == nil || !strings.Contains(err.Error(), "137") || !strings.Contains(err.Error(), "--brain-memory") {
		t.Fatalf("err = %v", err)
	}
}
