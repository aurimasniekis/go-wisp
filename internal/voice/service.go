package voice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Errors.
var (
	// ErrOff means the side is not configured or not available.
	ErrOff = errors.New("voice: off")
	// ErrDown means the side is down (failing); see Status.
	ErrDown = errors.New("voice: down")
	// ErrNothingToSay means the text has nothing to speak.
	ErrNothingToSay = errors.New("voice: nothing to say")
)

// requestTimeout bounds one provider request.
const requestTimeout = 45 * time.Second

// Observer receives measurements (the metrics); every method must be
// cheap.
type Observer interface {
	// Request is one provider request: side "tts" or "stt", result "ok",
	// "error" or "cached", and how long it took.
	Request(side, provider, result string, took time.Duration)
	// Billed is what a provider charges for: characters spoken, audio
	// transcribed.
	Billed(provider string, chars int, audio time.Duration)
}

type nopObserver struct{}

func (nopObserver) Request(string, string, string, time.Duration) {}
func (nopObserver) Billed(string, int, time.Duration)             {}

// Config configures a Service.
type Config struct {
	Settings Settings
	// Lookup resolves a secret by name ("" when unset).
	Lookup func(name string) string
	Audio  *audiostore.Store
	Lines  *Lines
	// Observer gets measurements; none when nil.
	Observer Observer
	// OnChange is told when a side changes state.
	OnChange func(Change)
	Log      *slog.Logger
	Now      func() time.Time
}

// Service speaks and listens with the configured providers.
type Service struct {
	cfg Config
	obs Observer

	line   speech.Synthesizer
	stream speech.StreamSynthesizer
	ttsBy  string

	rec   speech.Transcriber
	recBy string
	fb    speech.Transcriber
	fbBy  string
	live  speech.Recognizer

	tts, stt *side
}

// New returns a Service. A side whose provider or key is missing is
// unavailable, with the reason in Status; New itself does not fail.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Lookup == nil {
		cfg.Lookup = func(string) string { return "" }
	}
	s := &Service{cfg: cfg, obs: cfg.Observer}
	if s.obs == nil {
		s.obs = nopObserver{}
	}
	s.tts = s.buildTTS()
	s.stt = s.buildSTT()
	return s
}

func (s *Service) key(ref string) (string, error) {
	name, ok := SecretName(ref)
	if !ok {
		return "", errors.New("the key is not a secret reference, ${NAME}")
	}
	v := s.cfg.Lookup(name)
	if v == "" {
		return "", fmt.Errorf("the secret %s is not set", name)
	}
	return v, nil
}

func (s *Service) buildTTS() *side {
	t := s.cfg.Settings.TTS
	if t.Provider == "" {
		return newSide("tts", StateOff, "", "no text-to-speech provider is configured", s.cfg.Now, s.cfg.OnChange)
	}
	unavailable := func(why string) *side {
		return newSide("tts", StateUnavailable, t.Provider, why, s.cfg.Now, s.cfg.OnChange)
	}
	p, ok := ttsProvider(t.Provider)
	if !ok {
		return unavailable(fmt.Sprintf("the provider %q is not available in this build", t.Provider))
	}
	key, err := s.key(t.Key)
	if err != nil {
		return unavailable(err.Error())
	}
	if s.line, err = p.Line(t, key); err != nil {
		return unavailable(err.Error())
	}
	if p.Stream != nil {
		if s.stream, err = p.Stream(t, key); err != nil {
			return unavailable(err.Error())
		}
	}
	s.ttsBy = t.Provider
	return newSide("tts", StateOK, t.Provider, "", s.cfg.Now, s.cfg.OnChange)
}

func (s *Service) buildSTT() *side {
	st := s.cfg.Settings.STT
	if st.Provider == "" {
		return newSide("stt", StateOff, "", "no speech-to-text provider is configured", s.cfg.Now, s.cfg.OnChange)
	}
	h := newSide("stt", StateOK, st.Provider, "", s.cfg.Now, s.cfg.OnChange)
	build := func(c STT) (speech.Transcriber, speech.Recognizer, error) {
		p, ok := sttProvider(c.Provider)
		if !ok {
			return nil, nil, fmt.Errorf("the provider %q is not available in this build", c.Provider)
		}
		key, err := s.key(c.Key)
		if err != nil {
			return nil, nil, err
		}
		rec, err := p.Recording(c, key)
		if err != nil {
			return nil, nil, err
		}
		var live speech.Recognizer
		if p.Live != nil {
			if live, err = p.Live(c, key); err != nil {
				return nil, nil, err
			}
		}
		return rec, live, nil
	}
	rec, live, err := build(st)
	if err != nil {
		return newSide("stt", StateUnavailable, st.Provider, err.Error(), s.cfg.Now, s.cfg.OnChange)
	}
	s.rec, s.recBy = rec, st.Provider
	var fbLive speech.Recognizer
	if st.Fallback != nil {
		if fb, fl, err := build(*st.Fallback); err == nil {
			s.fb, s.fbBy, fbLive = fb, st.Fallback.Provider, fl
		} else {
			s.cfg.Log.Warn("voice: stt fallback unavailable", "provider", st.Fallback.Provider, "err", err)
		}
	}
	if live != nil {
		opts := []speech.ResilientOption{speech.WithHealth(h.health), speech.WithLogger(s.cfg.Log)}
		if fbLive != nil {
			opts = append(opts, speech.WithFallback(fbLive))
		}
		if r, err := speech.NewResilient(live, opts...); err == nil {
			s.live = r
		} else {
			s.cfg.Log.Warn("voice: live recognition", "err", err)
		}
	}
	return h
}

// Status is the health of both sides.
type Status struct {
	TTS Side `json:"tts"`
	STT Side `json:"stt"`
}

// Status returns the health of both sides.
func (s *Service) Status() Status { return Status{TTS: s.tts.get(), STT: s.stt.get()} }

// Settings returns the settings the service was built with.
func (s *Service) Settings() Settings { return s.cfg.Settings }

// CanSpeak says whether text to speech can be tried now.
func (s *Service) CanSpeak() bool { return s.line != nil && s.tts.usable() }

// CanHear says whether speech to text can be tried now.
func (s *Service) CanHear() bool { return s.rec != nil && s.stt.usable() }

// Recognizer returns the live recognizer (calls), nil when there is none.
func (s *Service) Recognizer() speech.Recognizer { return s.live }

// StreamSynthesizer returns the streaming synthesizer (calls), nil when
// there is none.
func (s *Service) StreamSynthesizer() speech.StreamSynthesizer { return s.stream }

// Target says where a speech step belongs: whose trace, which source, which
// turn (so the item joins the turn's conversation), and the sink.
type Target struct {
	Operator string
	Source   string
	Span     string
	Sink     trace.Sink
}

func (s *Service) emit(t Target, typ string, data map[string]any) {
	if t.Sink == nil {
		return
	}
	now := s.cfg.Now()
	t.Sink.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: t.Operator, Span: t.Span, Source: t.Source,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "voice"}, Type: typ, Data: data})
}

func (s *Service) problem(t Target, sideName, provider string, err error, action string) {
	s.emit(t, "speech.problem", map[string]any{"side": sideName, "provider": provider, "error": err.Error(), "action": action})
}

// Spoken is a line spoken.
type Spoken struct {
	Line    *speech.Line
	LineID  string
	AudioID string
	Cached  bool
}

// Speak speaks text as one whole line (voice notes, the playground): a
// stored take of the same line when there is one, else the provider's,
// which is then stored. It emits speech.spoken, or speech.problem.
func (s *Service) Speak(ctx context.Context, t Target, text string) (Spoken, error) {
	return s.speak(ctx, t, text, "", "")
}

func (s *Service) speak(ctx context.Context, t Target, text, category, name string) (Spoken, error) {
	tts := s.cfg.Settings.TTS
	if speech.Blank(speech.StripTags(text)) {
		return Spoken{}, ErrNothingToSay
	}
	if s.line == nil {
		return Spoken{}, ErrOff
	}
	start := s.cfg.Now()
	if l, ok, err := s.cfg.Lines.Find(ctx, tts.Voice, Key(text)); err != nil {
		return Spoken{}, err
	} else if ok {
		sp, err := s.play(ctx, l)
		if err == nil {
			s.obs.Request("tts", s.ttsBy, "cached", s.cfg.Now().Sub(start))
			s.spokenItem(t, text, sp, start, "whole")
			return sp, nil
		}
		s.cfg.Log.Warn("voice: stored line unreadable; generating", "line", l.ID, "err", err)
	}
	if !s.tts.usable() {
		err := fmt.Errorf("%w: %s", ErrDown, s.tts.get().Error)
		s.problem(t, "tts", s.ttsBy, err, "not spoken")
		return Spoken{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	line, err := s.line.Synthesize(rctx, text)
	cancel()
	if err != nil {
		s.tts.fail(s.ttsBy, err)
		s.obs.Request("tts", s.ttsBy, "error", s.cfg.Now().Sub(start))
		s.problem(t, "tts", s.ttsBy, err, "not spoken")
		return Spoken{}, fmt.Errorf("voice: speak: %w", err)
	}
	s.tts.ok(s.ttsBy, false)
	s.obs.Request("tts", s.ttsBy, "ok", s.cfg.Now().Sub(start))
	s.obs.Billed(s.ttsBy, len([]rune(text)), 0)
	sp, err := s.store(ctx, line, text, category, name, tts.lineModel())
	if err != nil {
		return Spoken{}, err
	}
	s.spokenItem(t, text, sp, start, "whole")
	return sp, nil
}

// Greet speaks a greeting at random: one of texts (the persona's) or of the
// voice's stored greeting lines (made by Generate, say). A text is stored as
// a greeting line once made, so it plays at once the next time. It returns
// what was said.
func (s *Service) Greet(ctx context.Context, t Target, texts []string) (Spoken, string, error) {
	pool := slices.Clone(texts)
	if stored, err := s.cfg.Lines.List(ctx, LineQuery{Voice: s.cfg.Settings.TTS.Voice, Category: CategoryGreeting, Limit: 100}); err == nil {
		seen := map[string]bool{}
		for _, x := range pool {
			seen[Key(x)] = true
		}
		for _, l := range stored {
			if !seen[l.Key] {
				seen[l.Key] = true
				pool = append(pool, l.Text)
			}
		}
	}
	if len(pool) == 0 {
		return Spoken{}, "", ErrNothingToSay
	}
	text := pool[rand.IntN(len(pool))] //nolint:gosec // variety, not security
	sp, err := s.speak(ctx, t, text, CategoryGreeting, "")
	return sp, text, err
}

// SpeakStream speaks text for a live call: a stored line whole, at once;
// otherwise streamed, each piece of audio going to play as it arrives (the
// first long before the whole line would be made), and the finished take
// stored for next time. Without a streaming provider, or when the stream
// fails before any audio, it speaks the whole line instead. play is called
// from this goroutine; SpeakStream returns once all of it has been passed on.
func (s *Service) SpeakStream(ctx context.Context, t Target, text string, play func(audio.PCM)) (Spoken, error) {
	tts := s.cfg.Settings.TTS
	if speech.Blank(speech.StripTags(text)) {
		return Spoken{}, ErrNothingToSay
	}
	whole := func() (Spoken, error) {
		sp, err := s.speak(ctx, t, text, "", "")
		if err == nil {
			play(sp.Line.Audio)
		}
		return sp, err
	}
	if s.stream == nil || s.line == nil {
		return whole()
	}
	if _, ok, err := s.cfg.Lines.Find(ctx, tts.Voice, Key(text)); err != nil || ok || !s.tts.usable() {
		return whole() // stored (or the side is down: whole reports it)
	}
	start := s.cfg.Now()
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	st, err := s.stream.SynthesizeStream(rctx)
	if err != nil {
		s.cfg.Log.Warn("voice: stream; speaking the whole line", "err", err)
		return whole()
	}
	defer func() { _ = st.Close() }()
	go func() {
		if err := st.Write(rctx, text); err == nil {
			_ = st.CloseSend(rctx)
		}
	}()
	line := &speech.Line{Text: text}
	var first time.Duration
	for c, err := range st.Chunks(rctx) {
		if err != nil {
			if len(line.Audio.Samples) == 0 {
				s.cfg.Log.Warn("voice: stream; speaking the whole line", "err", err)
				return whole()
			}
			s.tts.fail(s.ttsBy, err)
			s.problem(t, "tts", s.ttsBy, err, "cut short")
			return Spoken{}, fmt.Errorf("voice: stream: %w", err)
		}
		if len(c.Audio.Samples) == 0 {
			continue
		}
		if len(line.Audio.Samples) == 0 {
			first = s.cfg.Now().Sub(start)
			line.Audio.Rate = c.Audio.Rate
		}
		line.Audio.Samples = append(line.Audio.Samples, c.Audio.Samples...)
		line.Align = append(line.Align, c.Align...)
		play(c.Audio)
	}
	if len(line.Audio.Samples) == 0 {
		return whole()
	}
	s.tts.ok(s.ttsBy, false)
	s.obs.Request("tts", s.ttsBy, "ok", first)
	s.obs.Billed(s.ttsBy, len([]rune(text)), 0)
	sp, err := s.store(ctx, line, text, "", "", tts.Model)
	if err != nil {
		s.cfg.Log.Warn("voice: store a streamed take", "err", err)
		sp = Spoken{Line: line}
	}
	s.spokenItemWith(t, text, sp, start, "stream", map[string]any{"first_audio_ms": first.Milliseconds()})
	return sp, nil
}

// Store keeps a finished line (a streamed take) in the voice-line store.
func (s *Service) Store(ctx context.Context, line *speech.Line, model string) (Spoken, error) {
	return s.store(ctx, line, line.Text, "", "", model)
}

func (s *Service) store(ctx context.Context, line *speech.Line, text, category, name, model string) (Spoken, error) {
	a, err := s.cfg.Audio.PutPCM(ctx, line.Audio)
	if err != nil {
		return Spoken{}, err
	}
	l, err := s.cfg.Lines.Add(ctx, Line{Voice: s.cfg.Settings.TTS.Voice, Text: text, Category: category, Name: name,
		Provider: s.ttsBy, Model: model, AudioID: a.ID, Align: line.Align, DurationMS: line.Audio.Duration().Milliseconds()})
	if err != nil {
		return Spoken{}, err
	}
	return Spoken{Line: line, LineID: l.ID, AudioID: a.ID}, nil
}

func (s *Service) play(ctx context.Context, l Line) (Spoken, error) {
	pcm, err := s.cfg.Audio.PCM(ctx, l.AudioID)
	if err != nil {
		return Spoken{}, err
	}
	if err := s.cfg.Lines.Played(ctx, l.ID); err != nil {
		s.cfg.Log.Warn("voice: count a play", "err", err)
	}
	return Spoken{Line: &speech.Line{Text: l.Text, Audio: pcm, Align: l.Align}, LineID: l.ID, AudioID: l.AudioID, Cached: true}, nil
}

func (s *Service) spokenItem(t Target, text string, sp Spoken, start time.Time, mode string) {
	s.spokenItemWith(t, text, sp, start, mode, nil)
}

func (s *Service) spokenItemWith(t Target, text string, sp Spoken, start time.Time, mode string, extra map[string]any) {
	tts := s.cfg.Settings.TTS
	model := tts.lineModel()
	if mode == "stream" {
		model = tts.Model
	}
	data := map[string]any{"text": text, "provider": s.ttsBy, "voice": tts.Voice, "model": model, "line": sp.LineID,
		"audio": sp.AudioID, "cached": sp.Cached, "mode": mode, "took_ms": s.cfg.Now().Sub(start).Milliseconds()}
	maps.Copy(data, extra)
	if sp.Line != nil {
		data["duration_ms"] = sp.Line.Audio.Duration().Milliseconds()
	}
	if !sp.Cached {
		data["characters"] = len([]rune(text))
	}
	s.emit(t, "speech.spoken", data)
}

// Heard is a recording transcribed.
type Heard struct {
	Text     string
	Language string
}

// Hear transcribes a recording (a voice note), the fallback provider taking
// over when the first fails, and emits speech.heard, or speech.problem. The
// recording is not kept: only text to speech is stored.
func (s *Service) Hear(ctx context.Context, t Target, pcm audio.PCM) (Heard, error) {
	if s.rec == nil {
		return Heard{}, ErrOff
	}
	if !s.stt.usable() {
		err := fmt.Errorf("%w: %s", ErrDown, s.stt.get().Error)
		s.problem(t, "stt", s.recBy, err, "not heard")
		return Heard{}, err
	}
	start := s.cfg.Now()
	tr, by, fallback, err := s.transcribe(ctx, pcm)
	took := s.cfg.Now().Sub(start)
	if err != nil {
		s.stt.fail(by, err)
		s.obs.Request("stt", by, "error", took)
		s.problem(t, "stt", by, err, "not heard")
		return Heard{}, fmt.Errorf("voice: hear: %w", err)
	}
	s.stt.ok(by, fallback)
	s.obs.Request("stt", by, "ok", took)
	s.obs.Billed(by, 0, pcm.Duration())
	h := Heard{Text: strings.TrimSpace(tr.Text), Language: tr.Language}
	s.emit(t, "speech.heard", map[string]any{"text": h.Text, "words": len(tr.Words), "language": h.Language, "provider": by,
		"duration_ms": pcm.Duration().Milliseconds(), "took_ms": took.Milliseconds()})
	return h, nil
}

// HeardLive records a live recognizer's final utterance (a call) as
// speech.heard; like Hear, no audio is kept.
func (s *Service) HeardLive(t Target, text, language string, tm LiveTiming) {
	s.obs.Request("stt", s.live.Name(), "ok", tm.Speech)
	data := map[string]any{"text": text, "language": language, "provider": s.live.Name(), "mode": "live",
		"took_ms": tm.Speech.Milliseconds()}
	if tm.Speech > 0 {
		data["speech_ms"] = tm.Speech.Milliseconds()
	}
	if tm.Commit > 0 {
		data["commit_ms"] = tm.Commit.Milliseconds()
	}
	s.emit(t, "speech.heard", data)
}

// LiveTiming is how a live transcript came about, as the recognizer's
// events show it (zero when they don't).
type LiveTiming struct {
	// Speech is from the first sign of speech (a speech-start event or the
	// first partial transcript) to the final transcript.
	Speech time.Duration
	// Commit is from the last partial transcript to the final one: about
	// how long after the operator stopped talking the transcript came.
	Commit time.Duration
}

// Problem records a speech problem found outside the service (a call's
// recognizer failing mid-call).
func (s *Service) Problem(t Target, side string, err error, action string) {
	by := s.ttsBy
	if side == "stt" {
		by = s.recBy
		s.stt.fail(by, err)
	} else {
		s.tts.fail(by, err)
	}
	s.problem(t, side, by, err, action)
}

func (s *Service) transcribe(ctx context.Context, pcm audio.PCM) (speech.Transcript, string, bool, error) {
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	tr, err := s.rec.Transcribe(rctx, pcm)
	cancel()
	if err == nil || s.fb == nil || speech.IsFatal(err) && errors.Is(err, speech.ErrInvalidRequest) {
		return tr, s.recBy, false, err
	}
	s.cfg.Log.Warn("voice: transcription failed; trying the fallback", "provider", s.recBy, "err", err)
	rctx, cancel = context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	tr, ferr := s.fb.Transcribe(rctx, pcm)
	if ferr != nil {
		return tr, s.fbBy, true, errors.Join(err, ferr)
	}
	return tr, s.fbBy, true, nil
}

// System returns a system line (LineSTTDown, LineTTSDown) to play: its
// recording in the current voice, else a built-in tone pattern (Cached and
// LineID empty then).
func (s *Service) System(ctx context.Context, name string) Spoken {
	text := s.cfg.Settings.SystemLine(name)
	if tts := s.cfg.Settings.TTS; tts.Voice != "" {
		if l, ok, err := s.cfg.Lines.Named(ctx, tts.Voice, name, text); err == nil && ok {
			if sp, err := s.play(ctx, l); err == nil {
				return sp
			}
		}
	}
	return Spoken{Line: &speech.Line{Text: text, Audio: Tone(name)}}
}

// RecordSystem records the system lines that are missing in the current
// voice (wisp voice seed, the Voice lines page). It returns how many it
// recorded.
func (s *Service) RecordSystem(ctx context.Context, t Target) (int, error) {
	tts := s.cfg.Settings.TTS
	n := 0
	for _, name := range []string{LineSTTDown, LineTTSDown} {
		text := s.cfg.Settings.SystemLine(name)
		if _, ok, err := s.cfg.Lines.Named(ctx, tts.Voice, name, text); err != nil {
			return n, err
		} else if ok {
			continue
		}
		// A named take, even when the same text is stored unnamed.
		if s.line == nil {
			return n, ErrOff
		}
		line, err := s.line.Synthesize(ctx, text)
		if err != nil {
			s.tts.fail(s.ttsBy, err)
			return n, fmt.Errorf("voice: record %s: %w", name, err)
		}
		s.tts.ok(s.ttsBy, false)
		s.obs.Billed(s.ttsBy, len([]rune(text)), 0)
		if _, err := s.store(ctx, line, text, CategorySystem, name, tts.lineModel()); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Tone is the built-in stand-in for a system line never recorded: two
// falling beeps for speech to text down, three for text to speech down, at
// DefaultRate.
func Tone(name string) audio.PCM {
	beeps := 2
	if name == LineTTSDown {
		beeps = 3
	}
	const rate = DefaultRate
	var out []int16
	for i := range beeps {
		f := 880.0 * math.Pow(0.8, float64(i))
		n := rate * 22 / 100
		for j := range n {
			// a short fade in and out against clicks
			env := math.Min(1, math.Min(float64(j), float64(n-j))/float64(rate/100))
			out = append(out, int16(6000*env*math.Sin(2*math.Pi*f*float64(j)/rate)))
		}
		out = append(out, make([]int16, rate*12/100)...)
	}
	out = append(out, make([]int16, rate*30/100)...)
	return audio.PCM{Rate: rate, Samples: out}
}
