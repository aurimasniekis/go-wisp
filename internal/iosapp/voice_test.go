package iosapp_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// fakeSpeech is both sides of a fake provider. It makes no request.
type fakeSpeech struct {
	mu sync.Mutex
	// heard is what every recording says; hearErr fails instead.
	heard   string
	hearErr error
	// hearHang holds the first so many transcripts for ever, whatever their
	// context says.
	hearHang int
	// sayErr fails speaking; sayHang holds it for ever.
	sayErr  error
	sayHang bool
	// hold, when set, is what speaking waits for first.
	hold chan struct{}

	heardCalls, sayCalls atomic.Int32
	said                 []string
	stuck                chan struct{} // closed at the test's end
}

func (f *fakeSpeech) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeSpeech) Transcribe(_ context.Context, pcm audio.PCM) (speech.Transcript, error) {
	n := int(f.heardCalls.Add(1))
	f.mu.Lock()
	text, err, hang := f.heard, f.hearErr, n <= f.hearHang
	f.mu.Unlock()
	if hang {
		<-f.stuck
		return speech.Transcript{}, errors.New("over")
	}
	if pcm.Rate != 16000 || len(pcm.Samples) == 0 {
		return speech.Transcript{}, fmt.Errorf("got %d samples at %d Hz", len(pcm.Samples), pcm.Rate)
	}
	return speech.Transcript{Text: text}, err
}

func (f *fakeSpeech) Synthesize(_ context.Context, text string) (*speech.Line, error) {
	f.sayCalls.Add(1)
	f.mu.Lock()
	f.said = append(f.said, text)
	err, hang, hold := f.sayErr, f.sayHang, f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if hang {
		<-f.stuck
		return nil, errors.New("over")
	}
	if err != nil {
		return nil, err
	}
	return &speech.Line{Text: text, Audio: tone(2 * time.Second)}, nil
}

var fakes sync.Map // by the settings' model

var registerFakes = sync.OnceFunc(func() {
	get := func(model string) *fakeSpeech {
		f, _ := fakes.Load(model)
		return f.(*fakeSpeech)
	}
	voice.RegisterTTS("iostest", voice.TTSProvider{Line: func(s voice.TTS, _ string) (speech.Synthesizer, error) { return get(s.LineModel), nil }})
	voice.RegisterSTT("iostest", voice.STTProvider{Recording: func(s voice.STT, _ string) (speech.Transcriber, error) { return get(s.Model), nil }})
})

var fakeIDs atomic.Int32

// speechFor is a voice service over a fake; change may take a side away.
func speechFor(t *testing.T, change ...func(*voice.Settings)) (*voice.Holder, *fakeSpeech) {
	t.Helper()
	registerFakes()
	f := &fakeSpeech{heard: "Water the roses.", stuck: make(chan struct{})}
	id := fmt.Sprintf("m%d", fakeIDs.Add(1))
	fakes.Store(id, f)
	db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(f.stuck); _ = db.Close() })
	as, err := audiostore.New(db, filepath.Join(t.TempDir(), "audio"))
	if err != nil {
		t.Fatal(err)
	}
	s := voice.Settings{TTS: voice.TTS{Provider: "iostest", Key: "${K}", Voice: id, LineModel: id},
		STT: voice.STT{Provider: "iostest", Key: "${K}", Model: id}}
	for _, c := range change {
		c(&s)
	}
	svc := voice.New(voice.Config{Settings: s, Lookup: func(string) string { return "k" }, Audio: as, Lines: voice.NewLines(db)})
	h := voice.NewHolder(func(context.Context) (*voice.Service, error) { return svc, nil })
	if err := h.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	return h, f
}

func tone(d time.Duration) audio.PCM {
	s := make([]int16, int(d/time.Second)*16000)
	for i := range s {
		s[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/16000))
	}
	return audio.PCM{Rate: 16000, Samples: s}
}

// sendVoice uploads a tone of the operator and sends it.
func (w *wisp) sendVoice(t *testing.T, operator string, client int64) applog.Accepted {
	t.Helper()
	return w.sendVoiceTo(t, operator, applog.QuickChat, client)
}

func (w *wisp) sendVoiceTo(t *testing.T, operator string, chat, client int64) applog.Accepted {
	t.Helper()
	b, err := oggopus.Encode(tone(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	release, err := w.files.Admit(t.Context(), operator, int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	f, err := w.files.Save(t.Context(), operator, appfiles.Upload{Meta: appfiles.Meta{Kind: appfiles.KindVoice}, Body: bytes.NewReader(b)})
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := w.app.Accept(t.Context(), operator, applog.Send{ClientID: client, Chat: chat, Written: time.Now(), File: f.ID})
	if err != nil {
		t.Fatal(err)
	}
	w.gw.Wake(operator)
	return a
}

func (w *wisp) row(t *testing.T, id int64) applog.Row {
	t.Helper()
	r, err := w.app.Row(t.Context(), "me", id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// answersOf are the assistant's and the system's rows.
func (w *wisp) answersOf(t *testing.T) (out []applog.Row) {
	t.Helper()
	for _, r := range w.rows(t) {
		if r.From != applog.FromOperator {
			out = append(out, r)
		}
	}
	return out
}

func answerSpoken(id, _ string) string {
	return fmt.Sprintf(`<reply to="ios_client_voice" re=%q>[laughs] I will.</reply>`, id)
}

// A voice message is transcribed, given to the Front on its own source and
// answered by a voice message with the same words; a restart makes neither
// again.
func TestVoiceBothWays(t *testing.T) {
	t.Parallel()
	db, m := seeded(t), &model{say: answerSpoken}
	h, f := speechFor(t)
	w := run(t, db, m, options{speech: h})
	a := w.sendVoice(t, "me", 1)
	w.settled(t)

	r := w.row(t, a.ID)
	if r.Transcript != applog.TranscriptDone || r.Text != "Water the roses." || r.Format != "plain" || r.State != applog.StateDone {
		t.Errorf("the voice message: %+v", r)
	}
	if env := m.sent(); !strings.Contains(env, `source="ios_client_voice"`) || !strings.Contains(env, "Water the roses.") ||
		strings.Contains(env, "voice.ogg") {
		t.Errorf("the Front got: %s", env)
	}
	out := w.answersOf(t)
	if len(out) != 1 || out[0].Text != "I will." || out[0].Format != "plain" || out[0].ReplyTo != a.ID || out[0].Attachment == nil {
		t.Fatalf("answers: %+v", out)
	}
	file := out[0].Attachment
	if file.Kind != "voice" || file.MIME != "audio/ogg" || len(file.Waveform) != 84 || file.Duration.Int64 != 2 {
		t.Errorf("the file: %+v", file)
	}
	b, err := w.files.Voice(t.Context(), "me", file.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := oggopus.Probe(b); err != nil || info.Channels != 1 || int64(len(b)) != file.Size {
		t.Errorf("the audio: %+v, %v", info, err)
	}
	f.set(func() {
		if !slices.Equal(f.said, []string{"[laughs] I will."}) {
			t.Errorf("spoken: %q", f.said)
		}
	})

	w.stop(t)
	w = run(t, db, m, options{speech: h})
	w.send(t, 2, "and again", 0)
	w.settled(t)
	if n, s := f.heardCalls.Load(), f.sayCalls.Load(); n != 1 || s != 1 {
		t.Errorf("after a restart: %d transcripts and %d spoken", n, s)
	}
}

// Without words the Front gets nothing, and a line says why, once.
func TestVoiceUnheard(t *testing.T) {
	t.Parallel()
	const (
		unavailable = "I can't listen to voice notes right now. Send me a text instead."
		unreadable  = "I couldn't open that voice note. Could you send it again, or type it?"
		empty       = "I couldn't make out any words in that voice note."
	)
	tests := []struct {
		name, reason, line string
		settings           func(*voice.Settings)
		fake               func(*fakeSpeech)
		// broken damages the stored file.
		broken func(t *testing.T, w *wisp, id string)
	}{
		{name: "off", reason: "unavailable", line: unavailable, settings: func(s *voice.Settings) { s.STT = voice.STT{} }},
		{name: "off, with the setup's line", reason: "unavailable", line: "Not now.", settings: func(s *voice.Settings) {
			s.STT, s.SystemLines = voice.STT{}, map[string]string{voice.LineSTTDown: "Not now."}
		}},
		{name: "fails", reason: "unavailable", line: unavailable, fake: func(f *fakeSpeech) { f.hearErr = errors.New("no") }},
		{name: "hangs", reason: "unavailable", line: unavailable, fake: func(f *fakeSpeech) { f.hearHang = 1 }},
		{name: "no audio in it", reason: "unreadable", line: unreadable, broken: func(t *testing.T, w *wisp, id string) { w.overwrite(t, id) }},
		{name: "cut short", reason: "unreadable", line: unreadable, broken: stored(func(path string) error {
			return os.Truncate(path, 10)
		})},
		{name: "of another size", reason: "unreadable", line: unreadable, broken: stored(func(path string) error {
			return os.WriteFile(path, make([]byte, 1<<16), 0o600)
		})},
		{name: "gone", reason: "unreadable", line: unreadable, broken: stored(os.Remove)},
		{name: "damaged description", reason: "unreadable", line: unreadable, broken: stored(func(path string) error {
			return os.WriteFile(filepath.Join(filepath.Dir(path), "meta.json"), []byte("{"), 0o600)
		})},
		{name: "no words", reason: "empty", line: empty, fake: func(f *fakeSpeech) { f.heard = "  " }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var change []func(*voice.Settings)
			if tt.settings != nil {
				change = append(change, tt.settings)
			}
			h, f := speechFor(t, change...)
			if tt.fake != nil {
				f.set(func() { tt.fake(f) })
			}
			m := &model{say: answerSpoken}
			o := options{speech: h, hear: 200 * time.Millisecond, held: tt.broken != nil}
			w := run(t, seeded(t), m, o)
			a := w.sendVoice(t, "me", 1)
			if tt.broken != nil {
				tt.broken(t, w, w.row(t, a.ID).File)
				if err := w.gw.Start(t.Context(), w.lm); err != nil {
					t.Fatal(err)
				}
			}
			w.settled(t)
			r := w.row(t, a.ID)
			if r.Transcript != applog.TranscriptFailed || r.TranscriptReason != tt.reason || r.State != applog.StateFailed || r.Text != "" || r.File == "" {
				t.Errorf("the voice message: %+v", r)
			}
			out := w.answersOf(t)
			if len(out) != 1 || out[0].From != applog.FromSystem || out[0].Text != tt.line || out[0].ReplyTo != a.ID {
				t.Errorf("answers: %+v", out)
			}
			if m.turns.Load() != 0 {
				t.Errorf("the Front had a turn: %s", m.sent())
			}
		})
	}
}

// stored does something to the path of a stored file.
func stored(do func(path string) error) func(*testing.T, *wisp, string) {
	return func(t *testing.T, w *wisp, id string) {
		t.Helper()
		_, path, err := w.store.Path("me", id)
		if err != nil {
			t.Fatal(err)
		}
		if err := do(path); err != nil {
			t.Fatal(err)
		}
	}
}

// overwrite replaces a file's bytes with as many zeros.
func (w *wisp) overwrite(t *testing.T, id string) {
	t.Helper()
	a, path, err := w.store.Path("me", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, a.Size), 0o600); err != nil {
		t.Fatal(err)
	}
}

// What is sent after a voice message waits for its transcript. A stop while it
// is made, or in the turn that follows, costs no words: one transcript is
// stored, and it is not asked for once it is.
func TestVoiceKeepsItsPlaceOverStops(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	var held atomic.Bool
	held.Store(true)
	m := &model{say: echo, before: func(ctx context.Context) error {
		if held.Load() {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	h, f := speechFor(t)
	f.set(func() { f.hearHang = 1 })
	w := run(t, db, m, options{speech: h})
	first := w.sendVoice(t, "me", 1)
	w.send(t, 2, "the second", 0)
	waitFor(t, "a transcript under way", func() bool { return f.heardCalls.Load() == 1 })
	if m.turns.Load() != 0 || w.row(t, first.ID).Transcript != applog.TranscriptPending {
		t.Fatalf("the text didn't wait: %s", m.sent())
	}
	w.stop(t) // during the transcript

	w = run(t, db, m, options{speech: h})
	waitFor(t, "a turn", func() bool { return m.turns.Load() == 1 })
	w.stop(t) // between the transcript and the end of the turn

	held.Store(false)
	w = run(t, db, m, options{speech: h})
	w.settled(t)
	if n := f.heardCalls.Load(); n != 2 {
		t.Errorf("transcripts asked: %d, want the one the stop cut and one more", n)
	}
	if env := m.sent(); !inOrder(env, "Water the roses.", "Water the roses.", "the second") {
		t.Errorf("the order: %s", env)
	}
}

// A transcript longer than a row is cut there, and the Front gets all of it,
// also after a restart, without asking for it again.
func TestVoiceLongTranscript(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	var held atomic.Bool
	held.Store(true)
	m := &model{say: answerSpoken, before: func(ctx context.Context) error {
		if held.Load() {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	h, f := speechFor(t)
	long := strings.Repeat("roses and more ", 1200) + "THE END"
	f.set(func() { f.heard = long })
	w := run(t, db, m, options{speech: h})
	a := w.sendVoice(t, "me", 1)
	waitFor(t, "a turn", func() bool { return m.turns.Load() == 1 })
	w.stop(t)
	held.Store(false)
	w = run(t, db, m, options{speech: h})
	w.settled(t)
	r := w.row(t, a.ID)
	if n := len([]rune(r.Text)); n > 16000 || n < 15000 || r.Heard != long {
		t.Errorf("the row has %d code points, and %d bytes beside", n, len(r.Heard))
	}
	if env := m.sent(); strings.Count(env, "THE END") != 2 || f.heardCalls.Load() != 1 {
		t.Errorf("turns with the end: %d, transcripts: %d", strings.Count(env, "THE END"), f.heardCalls.Load())
	}
}

// An answer that can't be spoken comes as text, once.
func TestVoiceAnswerAsText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		settings func(*voice.Settings)
		fake     func(*fakeSpeech)
	}{
		{name: "off", settings: func(s *voice.Settings) { s.TTS = voice.TTS{} }},
		{name: "fails", fake: func(f *fakeSpeech) { f.sayErr = errors.New("no") }},
		{name: "too slow", fake: func(f *fakeSpeech) { f.sayHang = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var change []func(*voice.Settings)
			if tt.settings != nil {
				change = append(change, tt.settings)
			}
			h, f := speechFor(t, change...)
			if tt.fake != nil {
				f.set(func() { tt.fake(f) })
			}
			db, m := seeded(t), &model{say: answerSpoken}
			w := run(t, db, m, options{speech: h, speak: 200 * time.Millisecond})
			w.sendVoice(t, "me", 1)
			w.settled(t)
			w.stop(t)
			f.set(func() { f.sayErr, f.sayHang = nil, false })
			w = run(t, db, m, options{speech: h})
			w.send(t, 2, "and again", 0)
			w.settled(t)
			var first []applog.Row
			for _, r := range w.answersOf(t) {
				if r.ReplyTo == 1 {
					first = append(first, r)
				}
			}
			if len(first) != 1 || first[0].Text != "I will." || first[0].File != "" {
				t.Errorf("answers: %+v", first)
			}
		})
	}
}

// Deliver doesn't wait for the audio, what follows it stays behind it, and a
// stop while it is made leaves it for the next start, as a voice message.
func TestVoiceAnswerStopped(t *testing.T) {
	t.Parallel()
	db, m := seeded(t), &model{say: answerSpoken}
	h, f := speechFor(t)
	f.set(func() { f.sayHang = true })
	w := run(t, db, m, options{speech: h})
	w.sendVoice(t, "me", 1)
	waitFor(t, "an answer being spoken", func() bool { return f.sayCalls.Load() == 1 })
	w.deliver(t, "other", front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Text: "News.", N: 1})
	if out := w.answersOf(t); len(out) != 0 {
		t.Fatalf("stored before the audio: %+v", out)
	}
	w.stop(t)
	f.set(func() { f.sayHang = false })
	w = run(t, db, m, options{speech: h})
	w.settled(t)
	out := w.answersOf(t)
	if len(out) != 1 || out[0].File == "" || out[0].Text != "I will." {
		t.Errorf("answers: %+v", out)
	}
}

// What is too long for a row, or comes with files, is not spoken.
func TestVoiceAnswerInWriting(t *testing.T) {
	t.Parallel()
	h, f := speechFor(t)
	w := run(t, seeded(t), &model{say: answerSpoken}, options{speech: h, held: true})
	w.deliver(t, "long", front.Delivery{Kind: front.KindSend, Target: front.SourceAppVoice, Spoken: true, N: 1,
		Text: strings.Repeat("word ", 4000)})
	file := w.made(t, "c.txt", []byte("notes"))
	w.deliver(t, "files", front.Delivery{Kind: front.KindSend, Target: front.SourceAppVoice, Spoken: true, N: 1, Text: "Here."})
	w.deliver(t, "files2", front.Delivery{Kind: front.KindSend, Target: front.SourceAppVoice, Spoken: true, N: 1, Text: "Here.",
		Files: []attachment.Attachment{file}})
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the rows", func() bool { return len(w.rows(t)) == 4 })
	rows := w.rows(t)
	if rows[0].File != "" || rows[1].File != "" || rows[2].Attachment == nil || rows[2].Attachment.Kind != "voice" ||
		rows[3].Attachment == nil || rows[3].Attachment.Kind == "voice" || f.sayCalls.Load() != 1 {
		t.Errorf("rows: %+v, spoken %d", rows, f.sayCalls.Load())
	}
}

func twoOperators(t *testing.T) *store.DB {
	t.Helper()
	db := openDB(t, filepath.Join(t.TempDir(), "wisp.db"))
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}, {ID: "you", Name: "Alex Example"}}
	d.Brain.Image = "brain:test"
	if _, err := setup.Seed(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	return db
}

// A provider that hangs for one operator holds up nobody else.
func TestVoiceHangingProviderHoldsNobodyUp(t *testing.T) {
	t.Parallel()
	h, f := speechFor(t)
	f.set(func() { f.hearHang = 1 })
	w := run(t, twoOperators(t), &model{say: answerSpoken}, options{speech: h})
	w.sendVoice(t, "me", 1)
	waitFor(t, "a transcript under way", func() bool { return f.heardCalls.Load() == 1 })
	a := w.sendVoice(t, "you", 1)
	waitFor(t, "the other operator's transcript", func() bool {
		r, err := w.app.Row(t.Context(), "you", a.ID)
		return err == nil && r.Transcript == applog.TranscriptDone
	})
}

// At most two voice messages are decoded at once in the whole server.
func TestVoiceDecodedTwoAtOnce(t *testing.T) {
	t.Parallel()
	h, f := speechFor(t)
	w := run(t, twoOperators(t), &model{say: answerSpoken}, options{speech: h, held: true})
	var now, most atomic.Int32
	release := make(chan struct{})
	iosapp.HookDecode(w.gw, func() {
		n := now.Add(1)
		defer now.Add(-1)
		for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
		}
		<-release
	})
	for i := range int64(2) {
		w.sendVoice(t, "me", 1+i)
		w.sendVoice(t, "you", 1+i)
	}
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two being decoded", func() bool { return now.Load() == 2 })
	time.Sleep(50 * time.Millisecond) // time for a third, if one could
	close(release)
	waitFor(t, "every transcript", func() bool { return f.heardCalls.Load() == 4 })
	if n := most.Load(); n != 2 {
		t.Errorf("%d were decoded at once", n)
	}
}

// Without the source for voice messages the words are a text message, and the
// answer a text.
func TestVoiceWithoutItsSource(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Catalog.Sources = slices.DeleteFunc(d.Catalog.Sources, func(s front.Source) bool { return s.ID == front.SourceAppVoice })
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	h, f := speechFor(t)
	m := &model{say: echo}
	w := run(t, db, m, options{speech: h})
	w.sendVoice(t, "me", 1)
	w.settled(t)
	out := w.answersOf(t)
	if len(out) != 1 || out[0].Text != "Re: Water the roses." || out[0].File != "" || f.sayCalls.Load() != 0 {
		t.Errorf("answers: %+v, spoken %d; the Front got %s", out, f.sayCalls.Load(), m.sent())
	}
}

// A voice message that is still without a transcript when its day is over fails
// then, with no new message to notice it, and what followed it is answered.
func TestVoiceGivenUpByTheClock(t *testing.T) {
	t.Parallel()
	var behind atomic.Int64
	h, f := speechFor(t)
	f.set(func() { f.hearHang = 1 })
	w := run(t, seeded(t), &model{say: echo}, options{speech: h, held: true,
		now: func() time.Time { return time.Now().Add(-time.Duration(behind.Load())) }})
	behind.Store(int64(24*time.Hour - time.Second))
	a := w.sendVoice(t, "me", 1)
	behind.Store(0)
	w.send(t, 2, "the second", 0)
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	w.settled(t)
	if r := w.row(t, a.ID); r.State != applog.StateFailed || r.TranscriptReason != applog.ReasonUnavailable {
		t.Errorf("the voice message: %+v", r)
	}
	if out := w.answersOf(t); len(out) != 2 || out[0].From != applog.FromSystem || out[1].Text != "Re: the second" {
		t.Errorf("answers: %+v", out)
	}
}

// A file that can't be read for the moment is tried again, but not for long.
func TestVoiceFileNotReadableForTheMoment(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		limit time.Duration
		back  bool
	}{
		{name: "comes back", limit: time.Hour, back: true},
		{name: "stays away", limit: time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, f := speechFor(t)
			var tries atomic.Int32
			w := run(t, seeded(t), &model{say: echo}, options{speech: h, held: true, later: tt.limit})
			iosapp.HookDecode(w.gw, func() { tries.Add(1) })
			a := w.sendVoice(t, "me", 1)
			w.send(t, 2, "the second", 0)
			// Without its marker the whole store counts as missing.
			away := w.files.Marker() + ".away"
			if err := os.Rename(w.files.Marker(), away); err != nil {
				t.Fatal(err)
			}
			if err := w.gw.Start(t.Context(), w.lm); err != nil {
				t.Fatal(err)
			}
			if tt.back {
				waitFor(t, "a second try", func() bool { return tries.Load() > 1 })
				if r := w.row(t, a.ID); r.Transcript != applog.TranscriptPending {
					t.Fatalf("given up: %+v", r)
				}
				if err := os.Rename(away, w.files.Marker()); err != nil {
					t.Fatal(err)
				}
			}
			w.settled(t)
			r, out := w.row(t, a.ID), w.answersOf(t)
			switch {
			case len(out) == 0 || out[len(out)-1].Text != "Re: the second":
				t.Errorf("answers: %+v", out)
			case tt.back && (r.Transcript != applog.TranscriptDone || f.heardCalls.Load() != 1):
				t.Errorf("the voice message: %+v", r)
			case !tt.back && (r.TranscriptReason != applog.ReasonUnavailable || tries.Load() < 2):
				t.Errorf("the voice message after %d tries: %+v", tries.Load(), r)
			}
		})
	}
}

// With the file store missing, the voice messages that wait don't each take
// their own limit: the ones behind count from when it was found missing.
func TestVoiceStoreMissingForSeveral(t *testing.T) {
	t.Parallel()
	const notes = 8
	h, _ := speechFor(t)
	var tries atomic.Int32
	// Retry outlasts the limit: the first two are tried twice each.
	w := run(t, seeded(t), &model{say: echo}, options{speech: h, held: true, later: 500 * time.Millisecond, retry: time.Second})
	iosapp.HookDecode(w.gw, func() { tries.Add(1) })
	var sent []applog.Accepted
	for i := range notes {
		sent = append(sent, w.sendVoice(t, "me", int64(i+1)))
	}
	if err := os.Remove(w.files.Marker()); err != nil {
		t.Fatal(err)
	}
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	w.settled(t)
	for _, a := range sent {
		if r := w.row(t, a.ID); r.TranscriptReason != applog.ReasonUnavailable {
			t.Errorf("a voice message: %+v", r)
		}
	}
	if n := tries.Load(); n > notes+2 {
		t.Errorf("%d tries, want one for each behind the first two", n)
	}
}

// A second answer to a message is dropped without its audio being made, also by
// the next start.
func TestVoiceDroppedAnswerIsNotSpoken(t *testing.T) {
	t.Parallel()
	h, f := speechFor(t)
	w := run(t, seeded(t), &model{say: echo}, options{speech: h})
	answer := front.Delivery{Kind: front.KindReply, Target: front.SourceAppVoice, Spoken: true, Re: "m-1", N: 1, Text: "Yes."}
	w.deliver(t, "one", answer)
	answer.Text = "Yes, again." // another line: the voice store can't give it
	w.deliver(t, "two", answer)
	w.deliver(t, "after", front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Text: "News.", N: 1})
	waitFor(t, "the rows", func() bool { return len(w.rows(t)) == 2 })
	if n := f.sayCalls.Load(); n != 1 {
		t.Errorf("spoken %d times", n)
	}
}
