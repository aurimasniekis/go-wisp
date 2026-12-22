package memory_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"

	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
	"github.com/aurimasniekis/go-wisp/internal/memory"
)

func TestDreamWithoutClaudeCodeNamesTheFix(t *testing.T) {
	db := openDB(t)
	w := &world{t: t, db: db, now: time.Now().Add(-time.Hour)}
	w.conv("c1", "me", false)
	w.item("me", "c1", "operator.message", map[string]any{"text": "My sister Ona's birthday is on 3 May."})
	svc, err := memory.New(memory.Config{DB: db,
		Options: []headless.Option{headless.WithBinary(t.TempDir() + "/claude")}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Dream(t.Context(), "me", memory.Settings{Enabled: true})
	if !errors.Is(err, headless.ErrNotFound) || !strings.Contains(err.Error(), claudeauth.MissingHost) {
		t.Fatalf("error %v", err)
	}
}
