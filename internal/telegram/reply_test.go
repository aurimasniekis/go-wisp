package telegram

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// replyMessage is a text sent as a reply to the message id of chat.
func replyMessage(id, from, chat, to int64, text string) td.Update {
	return update("updateNewMessage", map[string]any{"message": map[string]any{"id": id, "chat_id": from,
		"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": from},
		"reply_to":  map[string]any{"@type": "messageReplyToMessage", "chat_id": chat, "message_id": to},
		"content":   map[string]any{"@type": "messageText", "text": map[string]any{"text": text}}}})
}

// TestReplyNamesItsNote: a reply to a message that carried a brain's note is
// passed on with that note, whichever part of the text it replies to; any
// other reply is passed on as one, with no note.
func TestReplyNamesItsNote(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	ctx := t.Context()
	op := f.a.Operators()[0]
	// The fake numbers what is sent from 1; TDLib then gives each its
	// lasting id.
	send := func(target string, d front.Delivery) {
		t.Helper()
		d.Kind, d.Target = front.KindSend, target
		if err := f.g.Deliver(ctx, op, d, "turn"); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("May it deploy? ", 400)
	send(SourceChat, front.Delivery{Re: "note-ask", Note: true, Text: long})         // two messages
	send(SourceVoice, front.Delivery{Re: "note-spoken", Note: true, Text: "Which?"}) // a voice note
	send(SourceChat, front.Delivery{Re: "tg-1", Text: "Hello."})                     // no note
	send(SourceChat, front.Delivery{Re: "note-unsent", Note: true, Text: "Still?"})  // no lasting id
	for i := range int64(4) {
		f.g.Handle(ctx, update("updateMessageSendSucceeded", map[string]any{"old_message_id": i + 1, "message": map[string]any{"id": 501 + i}}))
	}
	cases := []struct {
		name string
		u    td.Update
		want string
	}{
		{"no reply", textMessage(11, samUser, "yes"), ""},
		{"the first part", replyMessage(12, samUser, samUser, 501, "yes"), "note-ask"},
		{"the second part", replyMessage(13, samUser, samUser, 502, "yes"), "note-ask"},
		{"a voice note", replyMessage(14, samUser, samUser, 503, "yes"), "note-spoken"},
		{"a message without a note", replyMessage(15, samUser, samUser, 504, "yes"), "tg-504"},
		{"a message that is not known", replyMessage(16, samUser, samUser, 900, "yes"), "tg-900"},
		{"a temporary id", replyMessage(17, samUser, samUser, 1, "yes"), "tg-1"},
		{"another chat's message", replyMessage(18, samUser, 99, 501, "yes"), "tg-elsewhere"},
		{"a story", update("updateNewMessage", map[string]any{"message": map[string]any{"id": 19, "chat_id": samUser,
			"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": samUser},
			"reply_to":  map[string]any{"@type": "messageReplyToStory", "story_id": 1},
			"content":   map[string]any{"@type": "messageText", "text": map[string]any{"text": "yes"}}}}), "tg-elsewhere"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.g.Handle(ctx, tc.u)
			eventually(t, "the message", func() bool { return len(f.a.messages()) == i+1 })
			if got := f.a.messages()[i].ReplyTo; got != tc.want {
				t.Errorf("ReplyTo = %q, want %q", got, tc.want)
			}
		})
	}
}
