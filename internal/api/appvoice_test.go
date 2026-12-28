package api_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

type deaf struct{}

func (deaf) Transcribe(context.Context, audio.PCM) (speech.Transcript, error) {
	return speech.Transcript{}, nil
}

// The feature voice is there while speech to text is set up, and a voice
// message is sent as it is: its row waits for the transcript.
func TestAppVoice(t *testing.T) {
	t.Parallel()
	voice.RegisterSTT("apitest", voice.STTProvider{Recording: func(voice.STT, string) (speech.Transcriber, error) { return deaf{}, nil }})
	for _, tt := range []struct {
		name string
		stt  voice.STT
		want []any
	}{
		{"off", voice.STT{}, []any{"messages", "files", "groups", "progress", "other_channels", "inner", "topics"}},
		{"no key", voice.STT{Provider: "apitest", Key: "${NONE}"}, []any{"messages", "files", "groups", "progress", "other_channels", "inner", "topics"}},
		{"on", voice.STT{Provider: "apitest", Key: "${K}"}, []any{"messages", "files", "groups", "voice", "progress", "other_channels", "inner", "topics"}},
	} {
		h := voice.NewHolder(func(context.Context) (*voice.Service, error) {
			return voice.New(voice.Config{Settings: voice.Settings{STT: tt.stt}, Lookup: func(name string) string {
				if name == "K" {
					return "k"
				}
				return ""
			}}), nil
		})
		if err := h.Reload(t.Context()); err != nil {
			t.Fatal(err)
		}
		c, l, _ := appFilesServer(t, false, func(d *api.Deps, _ *appfiles.Options) { d.Voice = h })
		_, _, info := c.do("GET", "/app", nil)
		if f, _ := info["features"].([]any); !slices.Equal(f, tt.want) {
			t.Errorf("%s: features %v", tt.name, info["features"])
		}
		// A voice message is taken either way: without speech to text its row
		// says so later.
		note, err := oggopus.Encode(audio.PCM{Rate: 16000, Samples: make([]int16, 16000)})
		if err != nil {
			t.Fatal(err)
		}
		st, _, file := appUploadFile(c, "me", "audio/ogg", `{"kind":"voice"}`, string(note))
		if st != http.StatusCreated {
			t.Fatalf("%s: upload %d %v", tt.name, st, file)
		}
		id, _ := file["id"].(string)
		if st, _, body := c.do("POST", "/app/me/messages", withFile("1", id, nil)); st != http.StatusCreated {
			t.Fatalf("%s: send %d %v", tt.name, st, body)
		}
		rows := appRows(t, l)
		if len(rows) != 1 || rows[0].Transcript != applog.TranscriptPending || rows[0].Text != "" {
			t.Errorf("%s: rows %+v", tt.name, rows)
		}
		_, _, history := c.do("GET", "/app/me/chats/1/messages", nil)
		row := history["messages"].([]any)[0].(map[string]any)
		if inJSON(row["transcript"]) != `{"state":"pending"}` || row["format"] != nil {
			t.Errorf("%s: history %v", tt.name, row)
		}
	}
}
