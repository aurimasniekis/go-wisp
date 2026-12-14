package voice

import (
	"slices"
	"strings"
	"testing"
)

func TestElevenLabsRegistered(t *testing.T) {
	tts, stt := Providers()
	if !slices.Contains(tts, ElevenLabs) || !slices.Contains(stt, ElevenLabs) {
		t.Fatalf("providers: %v %v", tts, stt)
	}
	p := ttsProviders[ElevenLabs]
	cfg := TTS{Provider: ElevenLabs, Voice: "v1", Model: "eleven_flash_v2_5", LineModel: "eleven_v4", Settings: map[string]float64{"stability": 0.4, "use_speaker_boost": 1}}
	if _, err := p.Line(cfg, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stream(cfg, "key"); err != nil {
		t.Fatal(err)
	}
	cfg.Settings = map[string]float64{"warmth": 1}
	if _, err := p.Line(cfg, "key"); err == nil || !strings.Contains(err.Error(), `no setting "warmth"`) {
		t.Fatalf("unknown setting: %v", err)
	}
	s := sttProviders[ElevenLabs]
	if _, err := s.Recording(STT{Provider: ElevenLabs, Model: "scribe_v2", Language: "en"}, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Live(STT{Provider: ElevenLabs, LiveModel: "scribe_v3_live"}, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Live(STT{Provider: ElevenLabs}, ""); err == nil {
		t.Fatal("no key: no error")
	}
}

func TestDeepgramRegistered(t *testing.T) {
	_, stt := Providers()
	if !slices.Contains(stt, Deepgram) {
		t.Fatalf("providers: %v", stt)
	}
	p := sttProviders[Deepgram]
	if _, err := p.Recording(STT{Provider: Deepgram, Model: "nova-3"}, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Live(STT{Provider: Deepgram, Language: "en"}, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Live(STT{Provider: Deepgram}, ""); err == nil {
		t.Fatal("no key: no error")
	}
}
