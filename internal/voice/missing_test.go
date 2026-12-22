package voice_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"

	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

func TestWriterWithoutClaudeCodeNamesTheFix(t *testing.T) {
	w := voice.ClaudeWriter("haiku", 1, nil, headless.WithBinary(t.TempDir()+"/claude"))
	_, _, err := w(t.Context(), "prompt")
	if !errors.Is(err, headless.ErrNotFound) || !strings.Contains(err.Error(), claudeauth.MissingHost) {
		t.Fatalf("error %v", err)
	}
}
