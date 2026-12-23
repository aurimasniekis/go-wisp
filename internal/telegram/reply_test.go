package telegram

import (
	"errors"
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
		f.g.Handle(ctx, confirm(i+1, 501+i))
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

// TestEarlyConfirmationOfAnotherAccount: a verdict left from another account
// of wisp's, and so from before a new login, is not taken for a message with the same temporary id.
func TestEarlyConfirmationOfAnotherAccount(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	op := f.a.Operators()[0]
	f.g.Handle(t.Context(), confirm(1, 501)) // nothing is noted of it
	f.client.mu.Lock()
	f.client.account++
	f.client.mu.Unlock()
	f.g.newLogin()
	d := front.Delivery{Kind: front.KindSend, Target: SourceChat, Re: "note-ask", Note: true, Text: "Which day?"}
	if err := f.g.Deliver(t.Context(), op, d, "turn"); err != nil {
		t.Fatal(err)
	}
	f.g.Handle(t.Context(), confirm(1, 777))
	if got := f.repliedTo(t, f.g, 11, 501); got != "tg-501" {
		t.Errorf("the other account's id: ReplyTo = %q, want tg-501", got)
	}
	if got := f.repliedTo(t, f.g, 12, 777); got != "note-ask" {
		t.Errorf("the question: ReplyTo = %q, want note-ask", got)
	}
}

// TestSecondConfirmation: a verdict given twice records one note.
func TestSecondConfirmation(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	op := f.a.Operators()[0]
	d := front.Delivery{Kind: front.KindSend, Target: SourceChat, Re: "note-ask", Note: true, Text: "Which day?"}
	if err := f.g.Deliver(t.Context(), op, d, "turn"); err != nil {
		t.Fatal(err)
	}
	f.g.Handle(t.Context(), confirm(1, 501))
	f.g.Handle(t.Context(), confirm(1, 501))
	if n := len(f.a.itemsOf(itemNote)); n != 1 {
		t.Errorf("%d %s items, want 1", n, itemNote)
	}
	if got := f.repliedTo(t, f.g, 11, 501); got != "note-ask" {
		t.Errorf("ReplyTo = %q, want note-ask", got)
	}
}

// TestReplyLookupFails: when the items can't be asked, the message is still a
// reply to an unknown message; and the look has a time limit.
func TestReplyLookupFails(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	f.a.mu.Lock()
	f.a.noteErr = errors.New("database is locked")
	f.a.mu.Unlock()
	if got := f.repliedTo(t, f.g, 11, 501); got != "tg-501" {
		t.Errorf("ReplyTo = %q, want tg-501", got)
	}
	f.a.mu.Lock()
	defer f.a.mu.Unlock()
	if f.a.noteWait <= 0 || f.a.noteWait > sentNoteWait {
		t.Errorf("the look's time limit is %v, want at most %v", f.a.noteWait, sentNoteWait)
	}
}

// confirm is TDLib's verdict that the message queued as id was sent, with the
// lasting id a reply will name.
func confirm(id, lasting int64) td.Update {
	return update("updateMessageSendSucceeded", map[string]any{"old_message_id": id,
		"message": map[string]any{"id": lasting, "chat_id": samUser}})
}

// repliedTo gives g a reply of Sam's to the message to and returns what the
// assistants got as ReplyTo.
func (f *fixture) repliedTo(t *testing.T, g *Gateway, id, to int64) string {
	t.Helper()
	n := len(f.a.messages())
	g.Handle(t.Context(), replyMessage(id, samUser, samUser, to, "Saturday"))
	eventually(t, "the reply", func() bool { return len(f.a.messages()) == n+1 })
	return f.a.messages()[n].ReplyTo
}

// TestReplyNamesItsNoteOverARestart: the question a message carried is still
// known after a restart, when the gateway's memory is empty.
func TestReplyNamesItsNoteOverARestart(t *testing.T) {
	vs := voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil)
	f := newGateway(t, vs)
	op := f.a.Operators()[0]
	d := front.Delivery{Kind: front.KindSend, Target: SourceChat, Re: "note-ask", Note: true, Text: "Which day?"}
	if err := f.g.Deliver(t.Context(), op, d, "turn"); err != nil {
		t.Fatal(err)
	}
	f.g.Handle(t.Context(), confirm(1, 501))
	f.g.Close()
	g := f.restart(t, vs, nil)
	if got := f.repliedTo(t, g, 11, 501); got != "note-ask" {
		t.Errorf("ReplyTo = %q, want note-ask", got)
	}
	// The same id on another account of wisp's names another message.
	f.client.mu.Lock()
	f.client.account++
	f.client.mu.Unlock()
	if got := f.repliedTo(t, g, 12, 501); got != "tg-501" {
		t.Errorf("another account: ReplyTo = %q, want tg-501", got)
	}
}

// TestEarlyConfirmation: TDLib's verdict can be taken before the send has
// returned.
func TestEarlyConfirmation(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	op := f.a.Operators()[0]
	f.client.onSend = func(id int64) { f.g.Handle(t.Context(), confirm(id, 501)) }
	d := front.Delivery{Kind: front.KindSend, Target: SourceChat, Re: "note-ask", Note: true, Text: "Which day?"}
	if err := f.g.Deliver(t.Context(), op, d, "turn"); err != nil {
		t.Fatal(err)
	}
	if got := f.repliedTo(t, f.g, 11, 501); got != "note-ask" {
		t.Errorf("ReplyTo = %q, want note-ask", got)
	}
}
