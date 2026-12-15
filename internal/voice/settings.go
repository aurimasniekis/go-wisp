// Package voice turns spoken replies into audio and speech into text
// (docs/voice.md): providers through go-x speech, the voice-line store that
// reuses every line spoken before, stored audio, health per side and the
// speech items of the operator's trace.
package voice

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// Defaults.
const (
	DefaultDownHangup = 10 * time.Second
	// DefaultRate is the sample rate lines are made at.
	DefaultRate = 24000
)

// System line names (category CategorySystem).
const (
	LineSTTDown    = "stt_down"
	LineTTSDown    = "tts_down"
	CategorySystem = "system"
	// CategoryGreeting are the lines a call is greeted with.
	CategoryGreeting = "greeting"
)

// DefaultSystemLines are what the persona says when a side is down.
var DefaultSystemLines = map[string]string{
	LineSTTDown: "I can't hear you right now: my speech recognition isn't working. Send me a text instead.",
	LineTTSDown: "My voice isn't working right now. I'll text you instead.",
}

// Settings is the voice settings document.
type Settings struct {
	TTS TTS `yaml:"tts,omitempty" json:"tts"`
	STT STT `yaml:"stt,omitempty" json:"stt"`
	// DownHangup ends a call this long after a system line said a side is
	// down; 0 means DefaultDownHangup.
	DownHangup time.Duration `yaml:"down_hangup,omitempty" json:"down_hangup,omitempty"`
	// SystemLines overrides DefaultSystemLines by name.
	SystemLines map[string]string `yaml:"system_lines,omitempty" json:"system_lines,omitempty"`
}

// TTS configures text to speech.
type TTS struct {
	// Provider names a registered provider; empty turns text to speech off.
	Provider string `yaml:"provider,omitempty" json:"provider,omitempty"`
	// Key is a secret reference, ${NAME}.
	Key   string `yaml:"key,omitempty" json:"key,omitempty"`
	Voice string `yaml:"voice,omitempty" json:"voice,omitempty"`
	// Model is the streaming model (calls); LineModel the whole-line one
	// (voice notes), Model when empty.
	Model     string `yaml:"model,omitempty" json:"model,omitempty"`
	LineModel string `yaml:"line_model,omitempty" json:"line_model,omitempty"`
	// Rate is the sample rate lines are made at; 0 means DefaultRate.
	Rate int `yaml:"rate,omitempty" json:"rate,omitempty"`
	// Volume is how loud the voice is in calls and voice notes, in percent:
	// 100 is as generated, 50 is half (1–200; empty is 100). It applies to
	// stored lines too, so nothing needs re-recording.
	Volume int `yaml:"volume,omitempty" json:"volume,omitempty"`
	// Settings are the provider's voice settings (stability, similarity,
	// style, speed, …).
	Settings map[string]float64 `yaml:"settings,omitempty" json:"settings,omitempty"`
}

// STT configures speech to text.
type STT struct {
	// Provider names a registered provider; empty turns speech to text off.
	Provider string `yaml:"provider,omitempty" json:"provider,omitempty"`
	Key      string `yaml:"key,omitempty" json:"key,omitempty"`
	// LiveModel recognizes calls; Model transcribes recordings.
	LiveModel string `yaml:"live_model,omitempty" json:"live_model,omitempty"`
	Model     string `yaml:"model,omitempty" json:"model,omitempty"`
	// Language is a language code; empty detects it.
	Language string `yaml:"language,omitempty" json:"language,omitempty"`
	// Fallback takes over when the provider fails.
	Fallback *STT `yaml:"fallback,omitempty" json:"fallback,omitempty"`
}

var secretRef = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]{0,127})\}$`)

// SecretName returns the secret a key refers to.
func SecretName(key string) (string, bool) {
	m := secretRef.FindStringSubmatch(key)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// Validate reports what is wrong with s.
func (s Settings) Validate() error {
	var errs []error
	if s.DownHangup < 0 {
		errs = append(errs, fmt.Errorf("voice: down_hangup %v is negative", s.DownHangup))
	}
	if t := s.TTS; t.Provider != "" {
		if _, ok := SecretName(t.Key); !ok {
			errs = append(errs, errors.New("voice: tts: key must be a secret reference, ${NAME}"))
		}
		if t.Voice == "" {
			errs = append(errs, errors.New("voice: tts: voice is required"))
		}
		if t.Rate < 0 {
			errs = append(errs, fmt.Errorf("voice: tts: rate %d is negative", t.Rate))
		}
		if t.Volume < 0 || t.Volume > 200 {
			errs = append(errs, fmt.Errorf("voice: tts: volume %d%% is not between 1 and 200", t.Volume))
		}
	}
	for st, side := s.STT, "stt"; st.Provider != ""; side += ".fallback" {
		if _, ok := SecretName(st.Key); !ok {
			errs = append(errs, fmt.Errorf("voice: %s: key must be a secret reference, ${NAME}", side))
		}
		if st.Fallback == nil {
			break
		}
		st = *st.Fallback
	}
	for name := range s.SystemLines {
		if _, ok := DefaultSystemLines[name]; !ok {
			errs = append(errs, fmt.Errorf("voice: system_lines: unknown line %q", name))
		}
	}
	return errors.Join(errs...)
}

// Gain is the factor spoken audio is scaled by (TTS.Volume).
func (s Settings) Gain() float64 {
	if s.TTS.Volume <= 0 {
		return 1
	}
	return float64(s.TTS.Volume) / 100
}

// Louder returns p scaled by gain, clipped to 16 bits; p itself when the
// gain is 1.
func Louder(p audio.PCM, gain float64) audio.PCM {
	if gain == 1 || len(p.Samples) == 0 {
		return p
	}
	out := make([]int16, len(p.Samples))
	for i, v := range p.Samples {
		out[i] = int16(max(math.MinInt16, min(math.MaxInt16, math.Round(float64(v)*gain))))
	}
	p.Samples = out
	return p
}

// SystemLine returns the text of a system line.
func (s Settings) SystemLine(name string) string {
	if t := s.SystemLines[name]; t != "" {
		return t
	}
	return DefaultSystemLines[name]
}

// Hangup is how long a call goes on after a system line.
func (s Settings) Hangup() time.Duration {
	if s.DownHangup > 0 {
		return s.DownHangup
	}
	return DefaultDownHangup
}

// SampleRate is the rate providers make lines at.
func (t TTS) SampleRate() int {
	if t.Rate > 0 {
		return t.Rate
	}
	return DefaultRate
}

func (t TTS) lineModel() string {
	if t.LineModel != "" {
		return t.LineModel
	}
	return t.Model
}

// TTSProvider makes text-to-speech clients for settings and a key.
type TTSProvider struct {
	// Line makes whole lines (voice notes, the voice-line store).
	Line func(t TTS, key string) (speech.Synthesizer, error)
	// Stream makes streaming takes (calls); nil when the provider has none.
	Stream func(t TTS, key string) (speech.StreamSynthesizer, error)
}

// STTProvider makes speech-to-text clients for settings and a key.
type STTProvider struct {
	// Recording transcribes a whole recording (voice notes).
	Recording func(s STT, key string) (speech.Transcriber, error)
	// Live recognizes a live stream (calls); nil when the provider has none
	// (Recording is then made live with speech.Segmented).
	Live func(s STT, key string) (speech.Recognizer, error)
}

var (
	provMu       sync.RWMutex
	ttsProviders = map[string]TTSProvider{}
	sttProviders = map[string]STTProvider{}
)

// RegisterTTS adds a text-to-speech provider.
func RegisterTTS(name string, p TTSProvider) {
	provMu.Lock()
	defer provMu.Unlock()
	ttsProviders[name] = p
}

// RegisterSTT adds a speech-to-text provider.
func RegisterSTT(name string, p STTProvider) {
	provMu.Lock()
	defer provMu.Unlock()
	sttProviders[name] = p
}

// Providers lists the registered providers' names.
func Providers() (tts, stt []string) {
	provMu.RLock()
	defer provMu.RUnlock()
	for n := range ttsProviders {
		tts = append(tts, n)
	}
	for n := range sttProviders {
		stt = append(stt, n)
	}
	sort.Strings(tts)
	sort.Strings(stt)
	return tts, stt
}

func ttsProvider(name string) (TTSProvider, bool) {
	provMu.RLock()
	defer provMu.RUnlock()
	p, ok := ttsProviders[name]
	return p, ok
}

func sttProvider(name string) (STTProvider, bool) {
	provMu.RLock()
	defer provMu.RUnlock()
	p, ok := sttProviders[name]
	return p, ok
}
