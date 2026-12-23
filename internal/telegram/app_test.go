package telegram

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// What the items hold for the iOS app (docs/ios-app.md, "Rows from other
// channels").

func voiceUpdate(id int64, file int32, size int) map[string]any {
	return map[string]any{"message": map[string]any{"id": id, "chat_id": samUser,
		"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": samUser},
		"content": map[string]any{"@type": "messageVoiceNote", "voice_note": map[string]any{"duration": 1, "waveform": "AAEC",
			"voice": map[string]any{"id": file, "size": size}}}}}
}

// Voice notes both ways are kept, and one that isn't goes on without.
func TestVoiceNotesForTheApp(t *testing.T) {
	for _, keeps := range []bool{true, false} {
		f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, nil))
		f.g.cfg.Outbox = t.TempDir()
		var kept []VoiceNote
		f.g.cfg.KeepVoice = func(_ context.Context, operator string, v VoiceNote) *front.File {
			kept = append(kept, v)
			if !keeps || operator != "me" {
				return nil
			}
			return &front.File{ID: "f-1", Kind: "voice", Size: 3, Duration: v.Seconds, Waveform: v.Waveform}
		}
		providers.mu.Lock()
		providers.heard = "buy oat milk"
		providers.mu.Unlock()
		ogg, err := oggopus.Encode(audio.PCM{Rate: 48000, Samples: make([]int16, 48000)})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "voice.oga")
		if err := os.WriteFile(path, ogg, 0o600); err != nil {
			t.Fatal(err)
		}
		f.client.files = map[int32]string{9: path}
		f.g.Handle(t.Context(), update("updateNewMessage", voiceUpdate(31, 9, len(ogg))))
		eventually(t, "the transcript", func() bool { return len(f.a.messages()) == 1 })
		m := f.a.messages()[0]
		if m.Text != "buy oat milk" || (len(m.Files) == 1) != keeps {
			t.Errorf("keeps %v: message %+v", keeps, m)
		}
		if err := f.g.Deliver(t.Context(), f.a.Operators()[0], front.Delivery{Target: SourceVoice, Text: "On it.", N: 2}, "turn-v"); err != nil {
			t.Fatal(err)
		}
		if len(kept) != 2 || kept[0].Message != "tg-31" || kept[0].Waveform != "AAEC" || len(kept[0].OGG) != len(ogg) || kept[1].Message != "" || len(kept[1].OGG) == 0 {
			t.Fatalf("kept %+v", kept)
		}
		sent := 0
		for _, it := range f.a.itemsOf("telegram.message") {
			if d := data(it); d["direction"] == "out" {
				sent++
				if _, has := d["attachment"]; has != keeps || d["n"] != 2 && d["n"] != float64(2) {
					t.Errorf("keeps %v: item %v", keeps, d)
				}
			}
		}
		if sent != 1 {
			t.Errorf("%d items of the answer", sent)
		}
	}
}

// A voice note without words, a message nobody takes, and a call that isn't
// answered each have an item; the file of a message is named apart from its
// words.
func TestItemsForTheApp(t *testing.T) {
	t.Run("unheard", func(t *testing.T) {
		f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
		f.g.Handle(t.Context(), update("updateNewMessage", voiceUpdate(21, 9, 3)))
		eventually(t, "its item", func() bool { return len(f.a.itemsOf(front.ItemUnheard)) == 1 })
		it := f.a.itemsOf(front.ItemUnheard)[0]
		if d := data(it); it.Source != SourceVoice || d["id"] != "tg-21" || d["reason"] != front.UnheardUnavailable || d["line"] != f.client.snapshot().sent[0] {
			t.Errorf("item %+v", it)
		}
	})
	t.Run("untaken", func(t *testing.T) {
		f := newGateway(t, nil)
		f.a.fail = apperr.New(apperr.CodeNotFound, "no live assistant")
		for i := range 2 {
			f.g.Handle(t.Context(), textMessage(int64(11+i), samUser, "hello"))
		}
		eventually(t, "their items", func() bool { return len(f.a.itemsOf(front.ItemUntaken)) == 2 })
		its := f.a.itemsOf(front.ItemUntaken)
		if d := data(its[0]); d["id"] != "tg-11" || d["text"] != "hello" || d["line"] != excuseLine {
			t.Errorf("the first: %v", d)
		}
		if d := data(its[1]); d["id"] != "tg-12" || d["line"] != nil {
			t.Errorf("one that the first line covers: %v", d)
		}
	})
	t.Run("a call not answered", func(t *testing.T) {
		f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, speechtest.NewRecognizer("tgtest")))
		op := f.a.Operators()[0]
		if err := f.g.Deliver(t.Context(), op, front.Delivery{Kind: front.KindCall, Target: SourceCall, Text: "The backup failed.", N: 1}, "t1"); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the line in the chat", func() bool { return len(f.client.snapshot().sent) == 1 })
		its := f.a.itemsOf(front.ItemCompanion)
		if len(its) != 1 || its[0].Span != "t1" || its[0].Source != SourceCall || data(its[0])["target"] != SourceChat || data(its[0])["text"] != "The backup failed." {
			t.Errorf("items %+v", its)
		}
	})
	t.Run("a file", func(t *testing.T) {
		f := newGateway(t, nil)
		f.g.cfg.Attachments = attachment.New(t.TempDir())
		path := filepath.Join(t.TempDir(), "invoice")
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.client.files = map[int32]string{5: path}
		f.g.Handle(t.Context(), message(21, map[string]any{"@type": "messageDocument", "caption": map[string]any{"text": "the invoice"},
			"document": map[string]any{"file_name": "invoice.pdf", "mime_type": "application/pdf", "document": map[string]any{"id": 5, "size": 4}}}))
		eventually(t, "the message", func() bool { return len(f.a.messages()) == 1 })
		m := f.a.messages()[0]
		if m.Said != "the invoice" || len(m.Files) != 1 || m.Files[0].Name != "invoice.pdf" || !strings.HasPrefix(m.Text, "the invoice\n[document "+m.Files[0].ID) {
			t.Errorf("message %+v", m)
		}
	})
}
