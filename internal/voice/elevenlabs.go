package voice

import (
	"fmt"

	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
)

// ElevenLabs is the ElevenLabs provider's name (go-x elevenlabs): text to
// speech, streamed (calls) and whole (voice notes), and speech to text, live
// (Scribe realtime) and batch.
const ElevenLabs = "elevenlabs"

func init() {
	RegisterTTS(ElevenLabs, TTSProvider{
		Line:   func(t TTS, key string) (speech.Synthesizer, error) { return elevenTTS(t, t.lineModel(), key) },
		Stream: func(t TTS, key string) (speech.StreamSynthesizer, error) { return elevenTTS(t, t.Model, key) },
	})
	RegisterSTT(ElevenLabs, STTProvider{
		Recording: func(s STT, key string) (speech.Transcriber, error) { return elevenSTT(s, key) },
		Live:      func(s STT, key string) (speech.Recognizer, error) { return elevenSTT(s, key) },
	})
}

// elevenVoiceKeys are the TTS settings keys ElevenLabs takes (the Flash and
// Multilingual models; v3 and v4 ignore them).
var elevenVoiceKeys = []string{"stability", "similarity", "style", "speed", "use_speaker_boost"}

func elevenTTS(t TTS, model, key string) (elevenlabs.Client, error) {
	opts := []elevenlabs.Option{elevenlabs.WithVoice(t.Voice), elevenlabs.WithOutputRate(t.SampleRate())}
	if model != "" {
		opts = append(opts, elevenlabs.WithModel(model))
	}
	if len(t.Settings) > 0 {
		var vs elevenlabs.VoiceSettings
		for k, v := range t.Settings {
			switch k {
			case "stability":
				vs.Stability = &v
			case "similarity_boost", "similarity":
				vs.SimilarityBoost = &v
			case "style":
				vs.Style = &v
			case "speed":
				vs.Speed = &v
			case "use_speaker_boost":
				on := v != 0
				vs.UseSpeakerBoost = &on
			default:
				return elevenlabs.Client{}, fmt.Errorf("voice: tts: elevenlabs has no setting %q (one of %v)", k, elevenVoiceKeys)
			}
		}
		opts = append(opts, elevenlabs.WithVoiceSettings(vs))
	}
	return elevenlabs.New(key, opts...)
}

func elevenSTT(s STT, key string) (elevenlabs.Client, error) {
	var opts []elevenlabs.Option
	if s.LiveModel != "" {
		opts = append(opts, elevenlabs.WithRealtimeModel(s.LiveModel))
	}
	if s.Model != "" {
		opts = append(opts, elevenlabs.WithTranscribeModel(s.Model))
	}
	if s.Language != "" {
		opts = append(opts, elevenlabs.WithLanguage(s.Language))
	}
	return elevenlabs.New(key, opts...)
}
