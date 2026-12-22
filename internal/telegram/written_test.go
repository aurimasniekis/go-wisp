package telegram

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// sentAt is a message of the operator's sent at a time.
func sentAt(id int64, at time.Time, content map[string]any) td.Update {
	return update("updateNewMessage", map[string]any{"message": map[string]any{"id": id, "chat_id": samUser, "date": at.Unix(),
		"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": samUser}, "content": content}})
}

// TestMessageTime: a message counts from when it was written or spoken, not
// from when the gateway or the assistant got to it.
func TestMessageTime(t *testing.T) {
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, nil))
	f.g.cfg.Attachments = attachment.New(t.TempDir())
	providers.mu.Lock()
	providers.heard = "yes"
	providers.mu.Unlock()
	tone := audio.PCM{Rate: 48000, Samples: make([]int16, 48000)}
	for i := range tone.Samples {
		tone.Samples[i] = int16(8000 * math.Sin(float64(i)/10))
	}
	ogg, err := oggopus.Encode(tone)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, ogg, 0o600); err != nil {
		t.Fatal(err)
	}
	f.client.files = map[int32]string{9: path}

	before := time.Now()
	wrote := before.Add(-time.Minute).Truncate(time.Second)
	text := func(s string) map[string]any {
		return map[string]any{"@type": "messageText", "text": map[string]any{"text": s}}
	}
	for i, tc := range []struct {
		name    string
		date    time.Time
		content map[string]any
		want    time.Time // about now when zero
	}{
		{"text", wrote, text("yes"), wrote},
		{"file", wrote, map[string]any{"@type": "messageDocument", "document": map[string]any{"file_name": "a.txt", "document": map[string]any{"id": 9, "size": len(ogg)}}}, wrote},
		{"caption alone", wrote, map[string]any{"@type": "messageSticker", "caption": map[string]any{"text": "yes"}}, wrote},
		{"voice note", wrote, map[string]any{"@type": "messageVoiceNote", "voice_note": map[string]any{"duration": 20, "voice": map[string]any{"id": 9, "size": len(ogg)}}}, wrote.Add(-20 * time.Second)},
		{"no date", time.Unix(0, 0), text("yes"), time.Time{}},
		{"a clock ahead of ours", before.Add(time.Hour), text("yes"), time.Time{}},
	} {
		f.g.Handle(t.Context(), sentAt(int64(i+1), tc.date, tc.content))
		eventually(t, tc.name, func() bool { return len(f.a.messages()) == i+1 })
		got := f.a.messages()[i].At
		if tc.want.IsZero() {
			if got.Before(before) || got.After(time.Now()) {
				t.Errorf("%s: at %v, want now", tc.name, got)
			}
		} else if !got.Equal(tc.want) {
			t.Errorf("%s: at %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestCallWordsTime: what is said in a call counts from when the operator
// began to say it, and not from a noise before.
func TestCallWordsTime(t *testing.T) {
	rec := speechtest.NewRecognizer("tgtest", speechtest.Session{Steps: []speechtest.Step{
		{Event: speech.Event{Kind: speech.SpeechStarted}, AfterWrites: 1},
		{Event: speech.Event{Kind: speech.SpeechStarted}, AfterWrites: 2},
		{Event: speech.Event{Kind: speech.Partial, Text: "ye"}, AfterWrites: 3},
		{Event: speech.Event{Kind: speech.SpeechStarted}, AfterWrites: 3},
		{Event: speech.Event{Kind: speech.Final, Text: "yes"}, AfterWrites: 4},
	}})
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, rec))
	m := f.connect(t)
	write := func() {
		for range recognizerBatch {
			m.ev.Frames(make([]int16, FrameSize))
		}
	}
	f.g.mu.Lock()
	c := f.g.calls[testCall]
	f.g.mu.Unlock()
	// Speaking stops what plays, which shows that the start was heard.
	starts := func(n int) {
		t.Helper()
		c.mu.Lock()
		c.queue = make([]int16, 10*CallRate)
		c.mu.Unlock()
		write()
		eventually(t, "the start of speech", func() bool {
			got := 0
			for _, s := range f.callStates() {
				if s == "barge_in" {
					got++
				}
			}
			return got == n
		})
	}
	starts(1)
	noise := time.Now()
	starts(2)
	began := time.Now()
	starts(3) // while they speak
	write()
	eventually(t, "the words", func() bool { return len(f.a.messages()) == 1 })
	if at := f.a.messages()[0].At; !at.After(noise) || !at.Before(began) {
		t.Errorf("at %v, want between %v and %v", at, noise, began)
	}
}
