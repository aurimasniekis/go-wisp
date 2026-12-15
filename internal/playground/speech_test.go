package playground_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// tee passes items to both sinks.
type tee struct{ a, b trace.Sink }

func (t tee) Emit(it trace.Item) { t.a.Emit(it); t.b.Emit(it) }

var pgSynth = &speechtest.Synthesizer{Rate: 16000}

func init() {
	voice.RegisterTTS("pgtest", voice.TTSProvider{Line: func(voice.TTS, string) (speech.Synthesizer, error) { return pgSynth, nil }})
}

func TestPlaygroundSpeech(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	as, err := audiostore.New(db, filepath.Join(t.TempDir(), "audio"))
	if err != nil {
		t.Fatal(err)
	}
	svc := voice.New(voice.Config{Settings: voice.Settings{TTS: voice.TTS{Provider: "pgtest", Key: "${K}", Voice: "v"}},
		Lookup: func(string) string { return "k" }, Audio: as, Lines: voice.NewLines(db)})
	holder := voice.NewHolder(func(context.Context) (*voice.Service, error) { return svc, nil })

	mem := &trace.Mem{}
	sess := &script{answers: []string{
		`<reply to="telegram_voice" re="m1">On it, Sam.</reply>`,
		`<reply to="telegram_voice" re="m2">on it, Sam!</reply><send to="telegram_chat" re="m2">Details here.</send>`,
		`<reply to="telegram_voice" re="m3">Hello.</reply>`,
	}}
	m := playground.New(playground.Config{DB: db, Items: tee{trace.NewDBSink(db, nil), mem},
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			return assistant.Start(ctx, d, o)
		}, Voice: holder})
	if _, err := m.Start(ctx, "me", false); err != nil {
		t.Fatal(err)
	}
	r, err := m.Get("me")
	if err != nil {
		t.Fatal(err)
	}

	// Voice not loaded yet: text, with a notice.
	ev, err := r.Send(ctx, "telegram_voice", "can you do it", "can you do it", 0.82, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ev.Message.Spoken || ev.Delivery[0].Speech == nil || !strings.Contains(ev.Delivery[0].Speech.Error, "voice is off") {
		t.Fatalf("before load: %+v %+v", ev.Message, ev.Delivery[0].Speech)
	}

	if err := holder.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	ev, err = r.Send(ctx, "telegram_voice", "can you do it", "can you do it", 0.9, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.Delivery) != 2 {
		t.Fatalf("deliveries: %+v, problems %v", ev.Delivery, ev.Problems)
	}
	sp := ev.Delivery[0].Speech
	// "On it, Sam." was spoken in the first turn only as text; now it is new audio.
	if sp == nil || sp.Audio == "" || sp.Error != "" || sp.DurationMS == 0 {
		t.Fatalf("spoken: %+v", sp)
	}
	if ev.Delivery[1].Speech != nil {
		t.Fatalf("a text source got speech: %+v", ev.Delivery[1].Speech)
	}
	ev2, err := r.Send(ctx, "telegram_voice", "say it again", "say it again", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ev2.Delivery[0].Speech == nil || ev2.Delivery[0].Speech.Cached {
		t.Fatalf("hello: %+v", ev2.Delivery[0].Speech)
	}
	if got := pgSynth.Texts(); len(got) != 2 {
		t.Fatalf("provider spoke %q", got)
	}
	if _, obj, err := as.Open(ctx, sp.Audio); err != nil {
		t.Fatal(err)
	} else {
		_ = obj.Close()
	}

	var heard, spoken int
	for _, it := range mem.Items() {
		switch it.Type {
		case "speech.heard":
			heard++
			if it.Span == "" || it.Source != "telegram_voice" {
				t.Errorf("heard item: %+v", it)
			}
		case "speech.spoken":
			spoken++
			if it.Span != ev.Turn && it.Span != ev2.Turn {
				t.Errorf("spoken item outside its turn: %+v", it)
			}
		}
	}
	if heard != 3 || spoken != 2 {
		t.Fatalf("heard %d, spoken %d", heard, spoken)
	}
}
