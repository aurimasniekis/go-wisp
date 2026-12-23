package telegram

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// TestArrived: a text has arrived once Telegram has sent all of its messages,
// and never when one of them failed: then it is lost, which is told once.
func TestArrived(t *testing.T) {
	failed := func(id int64) td.Update {
		return update("updateMessageSendFailed", map[string]any{"old_message_id": id, "message": map[string]any{"id": id, "chat_id": samUser},
			"error": map[string]any{"@type": "error", "code": 400, "message": "no"}})
	}
	long := strings.Repeat("May it deploy? ", 400) // two messages
	for _, tc := range []struct {
		name, target, text string
		early              bool // the first verdict comes before the send returns
		verdicts           []td.Update
		want               []string // after each verdict
		lost               int
	}{
		{"a text", SourceChat, "May it?", false, []td.Update{confirm(1, 501)}, []string{SourceChat}, 0},
		{"a verdict before the send returned", SourceChat, "May it?", true, []td.Update{confirm(1, 501)}, []string{SourceChat}, 0},
		{"a voice note", SourceVoice, "May it?", false, []td.Update{confirm(1, 501)}, []string{SourceVoice}, 0},
		{"not sent", SourceChat, "May it?", false, []td.Update{failed(1)}, []string{""}, 1},
		{"a voice note not sent", SourceVoice, "May it?", false, []td.Update{failed(1)}, []string{""}, 1},
		{"neither message sent", SourceChat, long, false, []td.Update{failed(1), failed(2)}, []string{"", ""}, 1},
		{"two messages", SourceChat, long, false, []td.Update{confirm(1, 501), confirm(2, 502)}, []string{"", SourceChat}, 0},
		{"the second not sent", SourceChat, long, false, []td.Update{confirm(1, 501), failed(2)}, []string{"", ""}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
			seen, lost := "", 0
			d := front.Delivery{Kind: front.KindSend, Target: tc.target, Re: "note-ask", Note: true, Text: tc.text,
				Seen: func(source string) { seen += source }, Lost: func() { lost++ }}
			if tc.early {
				f.g.Handle(t.Context(), tc.verdicts[0])
			}
			if err := f.g.Deliver(t.Context(), f.a.Operators()[0], d, "turn"); err != nil {
				t.Fatal(err)
			}
			if seen != "" && !tc.early {
				t.Fatalf("it arrived on %q before Telegram said so", seen)
			}
			for i, v := range tc.verdicts {
				if !tc.early {
					f.g.Handle(t.Context(), v)
				}
				if seen != tc.want[i] {
					t.Errorf("after verdict %d: arrived on %q, want %q", i+1, seen, tc.want[i])
				}
			}
			if lost != tc.lost {
				t.Errorf("lost %d times, want %d", lost, tc.lost)
			}
		})
	}
}

// TestPlayed: what is said in a call has arrived once all of it has been played,
// and not when the operator cut it.
func TestPlayed(t *testing.T) {
	for _, cut := range []bool{false, true} {
		f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, speechtest.NewRecognizer("tgtest", speechtest.Session{})))
		c := f.g.newCall(testCall, samUser, f.a.Operators()[0], false, "", nil)
		var played atomic.Int32
		if err := c.say(t.Context(), "", "May it deploy the site?", func() { played.Add(1) }); err != nil {
			t.Fatal(err)
		}
		c.play(audio.PCM{Rate: CallRate, Samples: make([]int16, FrameSize)}) // something after it
		if cut {
			c.bargeIn()
		}
		if played.Load() != 0 {
			t.Fatal("it was played before the call's audio began")
		}
		go c.player()
		if !cut {
			eventually(t, "the end of it", func() bool { return played.Load() == 1 })
		}
		time.Sleep(100 * time.Millisecond)
		if n := played.Load(); cut && n != 0 || !cut && n != 1 {
			t.Errorf("cut %v: played %d times", cut, n)
		}
		c.cancel()
	}
}
