package telegram

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// TestForwardedMessage: a message the operator forwarded says so, a text, a
// caption, a voice note and a stored file alike; one they wrote doesn't.
func TestForwardedMessage(t *testing.T) {
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, speechtest.NewRecognizer("tgtest")))
	f.g.cfg.Attachments = attachment.New(t.TempDir())
	providers.mu.Lock()
	providers.heard = "yes"
	providers.mu.Unlock()
	ogg, err := oggopus.Encode(audio.PCM{Rate: 48000, Samples: make([]int16, 48000)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, ogg, 0o600); err != nil {
		t.Fatal(err)
	}
	f.client.files = map[int32]string{9: path}
	stored := map[string]any{"id": 9, "size": len(ogg)}
	contents := []map[string]any{
		{"@type": "messageText", "text": map[string]any{"text": "yes"}},
		{"@type": "messagePhoto", "caption": map[string]any{"text": "look"}},
		{"@type": "messageVoiceNote", "voice_note": map[string]any{"duration": 1, "voice": stored}},
		{"@type": "messageDocument", "document": map[string]any{"file_name": "a.txt", "document": stored}},
	}
	n := 0
	for _, content := range contents {
		for _, forwarded := range []bool{true, false} {
			m := map[string]any{"id": 11 + n, "chat_id": samUser,
				"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": samUser}, "content": content}
			if forwarded {
				m["forward_info"] = map[string]any{"@type": "messageForwardInfo", "origin": map[string]any{"@type": "messageOriginHiddenUser", "sender_name": "Alice"}}
			}
			f.g.Handle(t.Context(), update("updateNewMessage", map[string]any{"message": m}))
			n++
			eventually(t, "the message", func() bool { return len(f.a.messages()) == n })
			if got := f.a.messages()[n-1].Forwarded; got != forwarded {
				t.Errorf("%s: Forwarded = %v, want %v", content["@type"], got, forwarded)
			}
		}
	}
}
