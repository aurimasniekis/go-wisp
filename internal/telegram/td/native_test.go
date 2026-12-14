package td_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/libs"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// TestNative loads the real TDLib (WISP_NATIVE_TEST=1; it downloads the
// pinned libraries into a temporary directory, or uses WISP_NATIVE_DIR).
// It makes no request to Telegram: only synchronous td_execute calls.
func TestNative(t *testing.T) {
	if os.Getenv("WISP_NATIVE_TEST") != "1" {
		t.Skip("set WISP_NATIVE_TEST=1 to load the real TDLib")
	}
	dir := os.Getenv("WISP_NATIVE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	paths, err := libs.Install(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := td.Load(paths.TDJSON)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := td.Execute(lib, map[string]any{"@type": "setLogVerbosityLevel", "new_verbosity_level": 1}); err != nil {
		t.Fatal(err)
	}
	raw, err := td.Execute(lib, map[string]any{"@type": "getTextEntities", "text": "@telegram /test_command https://telegram.org"})
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Entities []struct {
			Offset, Length int
			Type           struct {
				Type string `json:"@type"`
			}
		}
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	want := []string{"textEntityTypeMention", "textEntityTypeBotCommand", "textEntityTypeUrl"}
	if len(v.Entities) != len(want) {
		t.Fatalf("entities = %s", raw)
	}
	for i, e := range v.Entities {
		if e.Type.Type != want[i] {
			t.Errorf("entity %d = %s, want %s", i, e.Type.Type, want[i])
		}
	}
	ft, err := td.ParseMarkdown(lib, "*bold* and _italic_")
	if err != nil || ft.Text != "bold and italic" || len(ft.Entities) != 2 {
		t.Errorf("markdown = %+v, %v", ft, err)
	}
	var e *td.Error
	if _, err := td.Execute(lib, map[string]any{"@type": "parseTextEntities", "text": "*unclosed", "parse_mode": map[string]any{"@type": "textParseModeMarkdown", "version": 2}}); err == nil {
		t.Error("bad markdown parsed")
	} else if !errors.As(err, &e) {
		t.Errorf("err = %T %v", err, err)
	}
	t.Logf("TDLib %s from %s: %s", libs.TDLibVersion, paths.TDJSON, raw)

	// A client, never given parameters: it waits for them and talks to no
	// server. Its first update is that state; getOption answers locally.
	c, err := td.Start(lib, td.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := td.Start(lib, td.Options{}); !errors.Is(err, td.ErrRunning) {
		t.Errorf("second client: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	opt, err := c.Call(ctx, map[string]any{"@type": "getOption", "name": "version"})
	if err != nil || !strings.Contains(string(opt), `"1.8.61"`) {
		t.Errorf("getOption version = %s, %v", opt, err)
	}
	select {
	case u := <-c.Updates():
		for u.Type == "updateOption" {
			u = <-c.Updates()
		}
		if s, ok := td.AuthStateOf(u); !ok || s.Type != td.AuthWaitParameters {
			t.Errorf("first update = %s", u.Raw)
		}
	case <-ctx.Done():
		t.Fatal("no authorization state")
	}
	if err := c.Close(ctx); err != nil {
		t.Errorf("close: %v", err)
	}
}
