package voice_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestKey(t *testing.T) {
	for in, want := range map[string]string{
		"Build finished!":                  "build finished",
		"  build   FINISHED. ":             "build finished",
		"[laughs] Build finished":          "[laughs] build finished",
		"[ Laughs ]build finished":         "[laughs] build finished",
		"It's done — isn’t it?":            "it's done isn't it",
		"Done [unclosed":                   "done unclosed",
		"3 tests failed, 2 passed":         "3 tests failed 2 passed",
		"...":                              "",
		"Labas, kaip sekasi? Ąžuolas ūžia": "labas kaip sekasi ąžuolas ūžia",
	} {
		if got := voice.Key(in); got != want {
			t.Errorf("Key(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidate(t *testing.T) {
	good := voice.Settings{TTS: voice.TTS{Provider: "x", Key: "${X_KEY}", Voice: "v"},
		STT: voice.STT{Provider: "y", Key: "${Y}", Fallback: &voice.STT{Provider: "z", Key: "${Z}"}}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]voice.Settings{
		"literal key":      {TTS: voice.TTS{Provider: "x", Key: "sk-123", Voice: "v"}},
		"no voice":         {TTS: voice.TTS{Provider: "x", Key: "${X}"}},
		"fallback literal": {STT: voice.STT{Provider: "y", Key: "${Y}", Fallback: &voice.STT{Provider: "z", Key: "abc"}}},
		"unknown line":     {SystemLines: map[string]string{"hello": "hi"}},
		"negative hangup":  {DownHangup: -time.Second},
	} {
		if s.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// clock is a settable clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// transcriber is a fake speech.Transcriber.
type transcriber struct {
	mu   sync.Mutex
	text string
	err  error
	n    int
}

func (f *transcriber) Transcribe(context.Context, audio.PCM) (speech.Transcript, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if f.err != nil {
		return speech.Transcript{}, f.err
	}
	return speech.Transcript{Text: f.text, Language: "en", Words: []speech.Word{{Text: f.text}}}, nil
}

type fixture struct {
	svc     *voice.Service
	synth   *speechtest.Synthesizer
	primary *transcriber
	backup  *transcriber
	sink    *trace.Mem
	audio   *audiostore.Store
	lines   *voice.Lines
	clock   *clock
	changes []voice.Change
}

var registerOnce sync.Once

// current is what the registered test providers hand out.
var current struct {
	mu      sync.Mutex
	synth   *speechtest.Synthesizer
	primary *transcriber
	backup  *transcriber
}

func register() {
	registerOnce.Do(func() {
		voice.RegisterTTS("test", voice.TTSProvider{Line: func(voice.TTS, string) (speech.Synthesizer, error) {
			current.mu.Lock()
			defer current.mu.Unlock()
			return current.synth, nil
		}, Stream: func(voice.TTS, string) (speech.StreamSynthesizer, error) {
			current.mu.Lock()
			defer current.mu.Unlock()
			return current.synth, nil
		}})
		voice.RegisterSTT("test", voice.STTProvider{Recording: func(voice.STT, string) (speech.Transcriber, error) {
			current.mu.Lock()
			defer current.mu.Unlock()
			return current.primary, nil
		}})
		voice.RegisterSTT("backup", voice.STTProvider{Recording: func(voice.STT, string) (speech.Transcriber, error) {
			current.mu.Lock()
			defer current.mu.Unlock()
			return current.backup, nil
		}})
	})
}

func settings() voice.Settings {
	return voice.Settings{
		TTS: voice.TTS{Provider: "test", Key: "${TTS_KEY}", Voice: "v1", Model: "m-stream", LineModel: "m-line"},
		STT: voice.STT{Provider: "test", Key: "${STT_KEY}", Fallback: &voice.STT{Provider: "backup", Key: "${STT_KEY}"}},
	}
}

func newFixture(t *testing.T, s voice.Settings) *fixture {
	t.Helper()
	register()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	as, err := audiostore.New(db, filepath.Join(t.TempDir(), "audio"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{synth: &speechtest.Synthesizer{Rate: 16000, PerChar: 10 * time.Millisecond}, primary: &transcriber{text: "hello there"},
		backup: &transcriber{text: "hello from backup"}, sink: &trace.Mem{}, audio: as, lines: voice.NewLines(db),
		clock: &clock{t: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}}
	current.mu.Lock()
	current.synth, current.primary, current.backup = f.synth, f.primary, f.backup
	current.mu.Unlock()
	var mu sync.Mutex
	f.svc = voice.New(voice.Config{Settings: s, Audio: as, Lines: f.lines, Now: f.clock.Now,
		Lookup: func(name string) string {
			if name == "TTS_KEY" || name == "STT_KEY" {
				return "secret"
			}
			return ""
		},
		OnChange: func(c voice.Change) { mu.Lock(); f.changes = append(f.changes, c); mu.Unlock() }})
	return f
}

func (f *fixture) target() voice.Target {
	return voice.Target{Operator: "op", Source: "playground_voice", Span: "turn-1", Sink: f.sink}
}

func (f *fixture) items(typ string) []trace.Item {
	var out []trace.Item
	for _, it := range f.sink.Items() {
		if it.Type == typ {
			out = append(out, it)
		}
	}
	return out
}

func data(it trace.Item) map[string]any {
	m, _ := it.Data.(map[string]any)
	return m
}

func TestSpeakStoresAndReusesLines(t *testing.T) {
	f := newFixture(t, settings())
	ctx := t.Context()

	first, err := f.svc.Speak(ctx, f.target(), "Build finished!")
	if err != nil {
		t.Fatal(err)
	}
	if first.Cached || first.AudioID == "" || first.LineID == "" {
		t.Fatalf("first = %+v, want a new stored line", first)
	}
	// The same line, written differently: the stored take, no provider call.
	second, err := f.svc.Speak(ctx, f.target(), "build finished.")
	if err != nil {
		t.Fatal(err)
	}
	if !second.Cached || second.LineID != first.LineID || second.AudioID != first.AudioID {
		t.Fatalf("second = %+v, want the stored take of %s", second, first.LineID)
	}
	if got := f.synth.Texts(); len(got) != 1 {
		t.Fatalf("provider spoke %q, want once", got)
	}
	// A different tag is a different line.
	if third, err := f.svc.Speak(ctx, f.target(), "[laughs] Build finished!"); err != nil || third.Cached {
		t.Fatalf("tagged line = %+v, %v; want a new line", third, err)
	}

	// The stored audio is the spoken audio.
	pcm, err := f.audio.PCM(ctx, first.AudioID)
	if err != nil {
		t.Fatal(err)
	}
	if pcm.Rate != 16000 || pcm.Duration() != first.Line.Audio.Duration() {
		t.Fatalf("stored %d Hz %v, spoken %d Hz %v", pcm.Rate, pcm.Duration(), first.Line.Audio.Rate, first.Line.Audio.Duration())
	}
	l, err := f.lines.Get(ctx, first.LineID)
	if err != nil {
		t.Fatal(err)
	}
	if l.Plays != 1 || l.Model != "m-line" || l.Provider != "test" || l.Voice != "v1" || len(l.Align) != len("Build finished!") {
		t.Fatalf("line = %+v", l)
	}

	items := f.items("speech.spoken")
	if len(items) != 3 {
		t.Fatalf("%d speech.spoken items, want 3", len(items))
	}
	it := items[1]
	if it.Span != "turn-1" || it.Trace != "op" || it.Source != "playground_voice" || data(it)["cached"] != true ||
		data(it)["audio"] != first.AudioID || data(it)["text"] != "build finished." {
		t.Fatalf("cached item = %+v", it)
	}
	if data(items[0])["characters"] != len("Build finished!") {
		t.Fatalf("first item bills %v characters", data(items[0])["characters"])
	}
	if _, ok := data(items[1])["characters"]; ok {
		t.Fatal("a stored take bills characters")
	}
}

func TestSpeakNothing(t *testing.T) {
	f := newFixture(t, settings())
	if _, err := f.svc.Speak(t.Context(), f.target(), " [sighs] … "); !errors.Is(err, voice.ErrNothingToSay) {
		t.Fatalf("err = %v, want ErrNothingToSay", err)
	}
}

func TestSpeakDownAndBack(t *testing.T) {
	f := newFixture(t, settings())
	ctx := t.Context()
	f.synth.Err = speech.ErrUnauthorized // fatal: down at once

	if _, err := f.svc.Speak(ctx, f.target(), "one"); err == nil {
		t.Fatal("no error")
	}
	if st := f.svc.Status().TTS; st.State != voice.StateDown || st.Error == "" {
		t.Fatalf("tts = %+v, want down", st)
	}
	if f.svc.CanSpeak() {
		t.Fatal("CanSpeak while down")
	}
	if p := f.items("speech.problem"); len(p) != 1 || data(p[0])["side"] != "tts" || p[0].Span != "turn-1" {
		t.Fatalf("problems = %+v", p)
	}
	// While down, no provider call.
	if _, err := f.svc.Speak(ctx, f.target(), "two"); !errors.Is(err, voice.ErrDown) {
		t.Fatalf("err = %v, want ErrDown", err)
	}
	if n := len(f.synth.Texts()); n != 1 {
		t.Fatalf("provider called %d times, want 1", n)
	}
	// A line stored earlier still plays while the provider is down.
	f.synth.Err = nil
	f.clock.Add(2 * time.Minute)
	if _, err := f.svc.Speak(ctx, f.target(), "three"); err != nil {
		t.Fatal(err)
	}
	if st := f.svc.Status().TTS; st.State != voice.StateOK {
		t.Fatalf("tts = %+v, want ok again", st)
	}
	f.synth.Err = speech.ErrUnauthorized
	f.svc.Speak(ctx, f.target(), "four") //nolint:errcheck // puts it down
	if sp, err := f.svc.Speak(ctx, f.target(), "Three!"); err != nil || !sp.Cached {
		t.Fatalf("stored line while down = %+v, %v", sp, err)
	}
	var states []string
	for _, c := range f.changes {
		if c.Side == "tts" {
			states = append(states, c.To.State)
		}
	}
	if len(states) != 3 || states[0] != voice.StateDown || states[1] != voice.StateOK || states[2] != voice.StateDown {
		t.Fatalf("changes = %v", states)
	}
}

func TestTemporaryFailuresPutDownAfterThree(t *testing.T) {
	f := newFixture(t, settings())
	f.synth.Err = speech.ErrUnavailable
	for i, want := range []string{voice.StateOK, voice.StateOK, voice.StateDown} {
		f.svc.Speak(t.Context(), f.target(), "x"+string(rune('a'+i))) //nolint:errcheck // failing on purpose
		if got := f.svc.Status().TTS.State; got != want {
			t.Fatalf("after %d failures: %s, want %s", i+1, got, want)
		}
	}
}

func TestHear(t *testing.T) {
	f := newFixture(t, settings())
	h, err := f.svc.Hear(t.Context(), f.target(), speechtest.Tone(16000))
	if err != nil {
		t.Fatal(err)
	}
	if h.Text != "hello there" {
		t.Fatalf("heard %+v", h)
	}
	it := f.items("speech.heard")
	if len(it) != 1 || data(it[0])["provider"] != "test" || it[0].Span != "turn-1" {
		t.Fatalf("items = %+v", it)
	}
	if _, ok := data(it[0])["audio"]; ok {
		t.Fatal("the operator's recording was stored")
	}
}

func TestHearFallback(t *testing.T) {
	f := newFixture(t, settings())
	f.primary.err = speech.ErrUnavailable
	h, err := f.svc.Hear(t.Context(), f.target(), speechtest.Tone(1600))
	if err != nil {
		t.Fatal(err)
	}
	if h.Text != "hello from backup" {
		t.Fatalf("heard %q", h.Text)
	}
	if st := f.svc.Status().STT; st.State != voice.StateDegraded || st.Provider != "backup" {
		t.Fatalf("stt = %+v, want degraded on backup", st)
	}
	f.backup.err = speech.ErrUnavailable
	if _, err := f.svc.Hear(t.Context(), f.target(), speechtest.Tone(1600)); err == nil {
		t.Fatal("no error with both down")
	}
	if p := f.items("speech.problem"); len(p) != 1 || data(p[0])["side"] != "stt" {
		t.Fatalf("problems = %+v", p)
	}
}

func TestUnavailable(t *testing.T) {
	s := settings()
	s.TTS.Provider = "nope"
	s.STT.Key = "${MISSING}"
	f := newFixture(t, s)
	st := f.svc.Status()
	if st.TTS.State != voice.StateUnavailable || st.STT.State != voice.StateUnavailable {
		t.Fatalf("status = %+v", st)
	}
	if _, err := f.svc.Speak(t.Context(), f.target(), "hi"); !errors.Is(err, voice.ErrOff) {
		t.Fatalf("err = %v, want ErrOff", err)
	}
	if _, err := f.svc.Hear(t.Context(), f.target(), speechtest.Tone(160)); !errors.Is(err, voice.ErrOff) {
		t.Fatalf("err = %v, want ErrOff", err)
	}

	off := newFixture(t, voice.Settings{}).svc.Status()
	if off.TTS.State != voice.StateOff || off.STT.State != voice.StateOff {
		t.Fatalf("off = %+v", off)
	}
}

func TestSystemLines(t *testing.T) {
	f := newFixture(t, settings())
	ctx := t.Context()

	tone := f.svc.System(ctx, voice.LineSTTDown)
	if tone.LineID != "" || tone.Line.Audio.Duration() == 0 || tone.Line.Text != voice.DefaultSystemLines[voice.LineSTTDown] {
		t.Fatalf("unrecorded = %+v", tone)
	}
	if voice.Tone(voice.LineTTSDown).Duration() <= voice.Tone(voice.LineSTTDown).Duration() {
		t.Fatal("the two tones are not told apart by length")
	}

	n, err := f.svc.RecordSystem(ctx, f.target())
	if err != nil || n != 2 {
		t.Fatalf("recorded %d, %v", n, err)
	}
	if n, _ := f.svc.RecordSystem(ctx, f.target()); n != 0 {
		t.Fatalf("recorded %d again", n)
	}
	sp := f.svc.System(ctx, voice.LineSTTDown)
	if sp.LineID == "" || !sp.Cached {
		t.Fatalf("recorded = %+v", sp)
	}
	l, err := f.lines.Get(ctx, sp.LineID)
	if err != nil || l.Category != voice.CategorySystem || l.Name != voice.LineSTTDown {
		t.Fatalf("line = %+v, %v", l, err)
	}

	// Changing the text makes the recording stale.
	s := settings()
	s.SystemLines = map[string]string{voice.LineSTTDown: "Can't hear you."}
	f2 := newFixture(t, s)
	if sp := f2.svc.System(ctx, voice.LineSTTDown); sp.LineID != "" || sp.Line.Text != "Can't hear you." {
		t.Fatalf("stale = %+v", sp)
	}
}

func TestListLines(t *testing.T) {
	f := newFixture(t, settings())
	ctx := t.Context()
	for _, s := range []string{"Morning!", "Build is green", "Build is red"} {
		if _, err := f.svc.Speak(ctx, f.target(), s); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.lines.List(ctx, voice.LineQuery{Text: "build"})
	if err != nil || len(got) != 2 || got[0].Text != "Build is red" {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if err := f.lines.SetCategory(ctx, got[0].ID, "status"); err != nil {
		t.Fatal(err)
	}
	if l, ok, err := f.lines.Category(ctx, "v1", "status"); err != nil || !ok || l.ID != got[0].ID {
		t.Fatalf("category = %+v %v %v", l, ok, err)
	}
	if err := f.lines.Delete(ctx, got[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := f.lines.Delete(ctx, got[0].ID); !errors.Is(err, voice.ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestLouder(t *testing.T) {
	p := audio.PCM{Rate: 16000, Samples: []int16{1000, -1000, 30000, -30000}}
	if got := voice.Louder(p, 0.5).Samples; !slices.Equal(got, []int16{500, -500, 15000, -15000}) {
		t.Errorf("half: %v", got)
	}
	if got := voice.Louder(p, 2).Samples; !slices.Equal(got, []int16{2000, -2000, 32767, -32768}) {
		t.Errorf("double, clipped: %v", got)
	}
	if p.Samples[0] != 1000 {
		t.Error("the made audio changed")
	}
	if g := (voice.Settings{TTS: voice.TTS{Volume: 60}}).Gain(); g != 0.6 {
		t.Errorf("gain %v", g)
	}
	if g := (voice.Settings{}).Gain(); g != 1 {
		t.Errorf("default gain %v", g)
	}
	bad := voice.Settings{TTS: voice.TTS{Provider: "x", Key: "${K}", Voice: "v", Volume: 300}}
	if err := bad.Validate(); err == nil {
		t.Error("volume 300: want an error")
	}
}

// TestGenerate: written lines are spoken and stored under the category;
// repeats, stored ones and overlong ones are skipped, and the prompt carries
// the persona, the category and the lines the voice already has.
func TestGenerate(t *testing.T) {
	f := newFixture(t, settings())
	ctx := t.Context()
	if _, err := f.svc.Speak(ctx, f.target(), "Hey there!"); err != nil { // stored, in no category
		t.Fatal(err)
	}
	var prompt string
	write := func(_ context.Context, p string) (string, float64, error) {
		prompt = p
		return "Here you go:\n" + `["[warmly] Hi, I'm here.", "[Warmly] hi, I'm here!", "Hey there!", "` + strings.Repeat("long ", 40) + `", "What's up?"]`, 0.04, nil
	}
	res, err := f.svc.Generate(ctx, voice.GenerateRequest{Category: "greeting", Count: 2,
		Speaker: voice.Speaker{Name: "Kit", Summary: "A calm helper.", Samples: []string{"Sure thing."}}, Target: f.target()}, write)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Kit", "A calm helper.", `"Sure thing."`, "Category: greeting", "JSON array"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	var made, skipped []string
	for _, g := range res.Lines {
		if g.Line != "" {
			made = append(made, g.Text)
		} else {
			skipped = append(skipped, g.Skipped)
		}
	}
	if !slices.Equal(made, []string{"[warmly] Hi, I'm here.", "What's up?"}) || !slices.Equal(skipped, []string{"a repeat", "already stored", "over 160 characters"}) || res.WriterCostUSD != 0.04 {
		t.Fatalf("made %q, skipped %q: %+v", made, skipped, res)
	}
	lines, err := f.lines.List(ctx, voice.LineQuery{Voice: "v1", Category: "greeting"})
	if err != nil || len(lines) != 2 {
		t.Fatalf("greeting lines %+v, %v", lines, err)
	}
	if none, err := f.lines.List(ctx, voice.LineQuery{Voice: "v1", Category: voice.NoCategory}); err != nil || len(none) != 1 || none[0].Text != "Hey there!" {
		t.Fatalf("lines with no category %+v, %v", none, err)
	}
	// A second request is told what the voice already has.
	if _, err := f.svc.Generate(ctx, voice.GenerateRequest{Category: "greeting", Count: 1, Target: f.target()}, write); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, `already has these`) || !strings.Contains(prompt, `"[warmly] Hi, I'm here."`) {
		t.Errorf("the second prompt doesn't list the stored lines:\n%s", prompt)
	}
	if _, err := f.svc.Generate(ctx, voice.GenerateRequest{Category: "weather", Count: 1}, write); err == nil {
		t.Error("an unknown category: want an error")
	}
}

// TestSpeakStream: a new line streams, its audio passed on as it arrives,
// and is stored with the streaming model; said again it plays whole, stored;
// a stream that fails before any audio falls back to the whole line.
func TestSpeakStream(t *testing.T) {
	f := newFixture(t, settings())
	ctx := t.Context()
	var got []int16
	play := func(p audio.PCM) { got = append(got, p.Samples...) }
	sp, err := f.svc.SpeakStream(ctx, f.target(), "On it, give me a second.", play)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Cached || sp.LineID == "" || len(got) == 0 || len(got) != len(sp.Line.Audio.Samples) {
		t.Fatalf("streamed %d samples, line %+v", len(got), sp)
	}
	it := f.items("speech.spoken")
	if len(it) != 1 || data(it[0])["mode"] != "stream" || data(it[0])["model"] != "m-stream" || data(it[0])["first_audio_ms"] == nil {
		t.Fatalf("spoken %+v", it)
	}
	l, err := f.lines.Get(ctx, sp.LineID)
	if err != nil || l.Model != "m-stream" {
		t.Fatalf("stored %+v, %v", l, err)
	}
	got = nil
	again, err := f.svc.SpeakStream(ctx, f.target(), "on it, give me a second", play)
	if err != nil || !again.Cached || again.LineID != sp.LineID || len(got) == 0 {
		t.Fatalf("again %+v, %v (%d samples)", again, err, len(got))
	}

	current.mu.Lock()
	f.synth.Err, f.synth.FailAfter = errors.New("socket closed"), 0
	current.mu.Unlock()
	got = nil
	if _, err := f.svc.SpeakStream(ctx, f.target(), "A different line.", play); err == nil {
		t.Fatal("with the provider failing both ways: want an error")
	}
	if len(got) != 0 {
		t.Fatal("played audio from a failed line")
	}
}
