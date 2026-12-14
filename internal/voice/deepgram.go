package voice

import (
	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
)

// Deepgram is the Deepgram provider's name (go-x deepgram): speech to text,
// live over the listen WebSocket (calls) and batch (voice notes). It has no
// text to speech here.
const Deepgram = "deepgram"

func init() {
	RegisterSTT(Deepgram, STTProvider{
		Recording: func(s STT, key string) (speech.Transcriber, error) {
			opts := deepgramOpts(s.Model, s.Language)
			if s.Language == "" {
				opts = append(opts, deepgram.WithDetectLanguage(true))
			}
			return deepgram.New(key, opts...)
		},
		Live: func(s STT, key string) (speech.Recognizer, error) {
			return deepgram.New(key, deepgramOpts(s.LiveModel, s.Language)...)
		},
	})
}

func deepgramOpts(model, lang string) []deepgram.Option {
	opts := []deepgram.Option{deepgram.WithSmartFormat(true)}
	if model != "" {
		opts = append(opts, deepgram.WithModel(model))
	}
	if lang != "" {
		opts = append(opts, deepgram.WithLanguage(lang))
	}
	return opts
}
