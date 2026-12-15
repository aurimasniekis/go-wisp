package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

// heard records the Front's prompts and answers like echo.
type heard struct {
	mu      sync.Mutex
	prompts []string
}

func (h *heard) Turn(ctx context.Context, prompt string) (front.Answer, error) {
	h.mu.Lock()
	h.prompts = append(h.prompts, prompt)
	h.mu.Unlock()
	return echo{}.Turn(ctx, prompt)
}

func (h *heard) Close() error { return nil }

// TestChatFiles: a file is uploaded, then sent in a chat message: the chat
// shows it, and the Front gets a line naming it.
func TestChatFiles(t *testing.T) {
	store := attachment.New(t.TempDir())
	h := &heard{}
	var lm *live.Manager
	c := newServerWith(t, func(d *api.Deps) {
		d.Attachments = store
		lm = live.New(live.Config{DB: d.DB, Start: func(ctx context.Context, sd setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return h, nil }
			o.State, o.Volume = nil, ""
			return assistant.Start(ctx, sd, o)
		}})
		d.Live = lm
		d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web")}
		lm.AddGateway(d.Chats[webchat.Source])
	})
	t.Cleanup(func() { _ = lm.Close() })

	upload := func(operator, name string, data []byte) (int, map[string]any) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile("file", name)
		_, _ = fw.Write(data)
		_ = mw.Close()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, c.srv.URL+api.Prefix+"/attachments/"+operator, &buf)
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	code, img := upload("me", "screenshot.png", png)
	if code != http.StatusCreated || img["kind"] != "photo" || img["mime"] != "image/png" || img["source"] != "web_chat" {
		t.Fatalf("upload: %d %v", code, img)
	}
	if code, out := upload("nobody", "x.png", png); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("another operator's upload: %d %v", code, out)
	}

	if code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": " "}); code != http.StatusUnprocessableEntity {
		t.Fatalf("empty: %d %v", code, out)
	}
	if code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"files": []string{"f-nope"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown file: %d %v", code, out)
	}
	code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"text": "what is this?", "files": []string{img["id"].(string)}})
	msg, _ := out["message"].(map[string]any)
	files, _ := msg["files"].([]any)
	if code != http.StatusOK || msg["text"] != "what is this?" || len(files) != 1 || files[0].(map[string]any)["name"] != "screenshot.png" {
		t.Fatalf("send: %d %v", code, out)
	}
	line := "[photo " + img["id"].(string) + ": screenshot.png, 16 B]"
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.mu.Lock()
		got := strings.Join(h.prompts, "\n")
		h.mu.Unlock()
		if strings.Contains(got, "what is this?\n"+line) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Front did not get %q:\n%s", line, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Files alone are a message too.
	if code, _, out := c.do(http.MethodPost, "/chat/me/messages", map[string]any{"files": []string{img["id"].(string)}}); code != http.StatusOK {
		t.Fatalf("files only: %d %v", code, out)
	}
}

// TestSecretFiles: the secrets folder's files are listed, read-only.
func TestSecretFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "PULSE_CREDS"), []byte("creds"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newServerWith(t, func(d *api.Deps) { d.SecretFiles = secrets.Files{Dir: dir} })
	code, _, out := c.do(http.MethodGet, "/secrets", nil)
	items, _ := out["items"].([]any)
	found := false
	for _, it := range items {
		s := it.(map[string]any)
		if s["name"] == "PULSE_CREDS" {
			found = s["source"] == "file"
		}
	}
	if code != http.StatusOK || !found {
		t.Fatalf("secrets: %d %v", code, out)
	}
}
