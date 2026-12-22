package claude

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"

	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
)

func TestStartWithoutClaudeCodeNamesTheFix(t *testing.T) {
	cfg := Config{Options: []headless.Option{headless.WithBinary(t.TempDir() + "/claude")}}
	_, err := Start(t.Context(), cfg, "", "prompt")
	if !errors.Is(err, headless.ErrNotFound) || !strings.Contains(err.Error(), claudeauth.MissingHost) {
		t.Fatalf("error %v", err)
	}
}
