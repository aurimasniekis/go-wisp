package telegram

import (
	"testing"

	"github.com/aurimasniekis/go-x/speech/speechtest"
)

// TestForwardedMessage: a message the operator forwarded says so, a text and a
// caption alike; one they wrote doesn't.
func TestForwardedMessage(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	contents := []map[string]any{
		{"@type": "messageText", "text": map[string]any{"text": "yes"}},
		{"@type": "messagePhoto", "caption": map[string]any{"text": "look"}},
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
