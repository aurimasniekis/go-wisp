package telegram

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// wrote is when the waiting messages were written.
var wrote = time.Now().Add(-time.Minute).Truncate(time.Second)

func message(id int64, content map[string]any) td.Update {
	return sentAt(id, wrote, content)
}

// restart is a new gateway over the same account and the same items, as
// after a restart of wisp.
func (f *fixture) restart(t *testing.T, vs *voice.Holder, files *attachment.Store) *Gateway {
	t.Helper()
	g := NewGateway(GatewayConfig{Client: f.client, Assistants: f.a, Voice: vs, Attachments: files})
	f.a.mu.Lock()
	f.a.g, f.a.fail = g, nil
	f.a.mu.Unlock()
	t.Cleanup(g.Close)
	if err := g.Resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	return g
}

// waitingFile is a gateway with a document whose download waits, and a text
// behind it.
func waitingFile(t *testing.T) (*fixture, *voice.Holder, *attachment.Store, chan struct{}) {
	t.Helper()
	vs := voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil)
	f := newGateway(t, vs)
	files := attachment.New(t.TempDir())
	f.g.cfg.Attachments = files
	held := make(chan struct{})
	f.client.held = map[int32]chan struct{}{5: held}
	doc := message(31, map[string]any{"@type": "messageDocument", "caption": map[string]any{"text": "the invoice"},
		"document": map[string]any{"file_name": "invoice.pdf", "document": map[string]any{"id": 5, "size": 4}}})
	text := message(32, map[string]any{"@type": "messageText", "text": map[string]any{"text": "and pay it"}})
	f.client.history = map[int64]td.Update{31: doc, 32: text}
	f.g.Handle(t.Context(), doc)
	f.g.Handle(t.Context(), text)
	return f, vs, files, held
}

// stop closes the gateway and the assistants under the download, then makes
// the file there for the next start.
func (f *fixture) stop(t *testing.T, held chan struct{}) {
	t.Helper()
	f.g.Close()
	f.a.mu.Lock()
	f.a.fail = apperr.New(apperr.CodeUnavailable, "the live assistants are shut down")
	f.a.mu.Unlock()
	close(held)
	time.Sleep(100 * time.Millisecond) // the old inbox runs out
	path := filepath.Join(t.TempDir(), "tdlib-file")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.client.mu.Lock()
	f.client.files, f.client.held = map[int32]string{5: path}, nil
	f.client.mu.Unlock()
}

func TestWaitingFileOverARestart(t *testing.T) {
	f, vs, files, held := waitingFile(t)
	f.stop(t, held)
	if m, s := f.a.messages(), f.client.snapshot().sent; len(m) != 0 || len(s) != 0 {
		t.Fatalf("at the stop: messages %+v, sent %q", m, s)
	}
	f.restart(t, vs, files)
	eventually(t, "both", func() bool { return len(f.a.messages()) == 2 })
	m := f.a.messages()
	if m[0].ID != "tg-31" || !strings.HasPrefix(m[0].Text, "the invoice\n[document f-") || m[1].ID != "tg-32" || m[1].Text != "and pay it" {
		t.Fatalf("messages %+v", m)
	}
	// They count from when they were written, not from this reading.
	if !m[0].At.Equal(wrote) || !m[1].At.Equal(wrote) {
		t.Errorf("at %v and %v, want %v", m[0].At, m[1].At, wrote)
	}
	// Taken in now: another start gives nothing.
	f.restart(t, vs, files)
	time.Sleep(100 * time.Millisecond)
	if n := len(f.a.messages()); n != 2 {
		t.Fatalf("given again: %+v", f.a.messages())
	}
}

func TestWaitingVoiceNoteOverARestart(t *testing.T) {
	vs := voiceFor(t, both(), &speechtest.Synthesizer{}, nil)
	providers.mu.Lock()
	providers.heard = "buy oat milk"
	providers.mu.Unlock()
	f := newGateway(t, vs)
	held := make(chan struct{})
	f.client.held = map[int32]chan struct{}{5: held}
	note := message(41, map[string]any{"@type": "messageVoiceNote",
		"voice_note": map[string]any{"duration": 1, "voice": map[string]any{"id": 5, "size": 100}}})
	f.client.history = map[int64]td.Update{41: note}
	f.g.Handle(t.Context(), note)
	f.stop(t, held)
	tone := audio.PCM{Rate: 48000, Samples: make([]int16, 48000)}
	for i := range tone.Samples {
		tone.Samples[i] = int16(8000 * math.Sin(float64(i)/10))
	}
	ogg, err := oggopus.Encode(tone)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.client.files[5], ogg, 0o600); err != nil {
		t.Fatal(err)
	}
	f.restart(t, vs, nil)
	eventually(t, "the note", func() bool { return len(f.a.messages()) == 1 })
	if m := f.a.messages()[0]; m.ID != "tg-41" || m.Source != SourceVoice || m.Text != "buy oat milk" || !m.At.Equal(wrote.Add(-time.Second)) {
		t.Fatalf("message %+v", m)
	}
	if s := f.client.snapshot().sent; len(s) != 0 {
		t.Fatalf("sent %q", s)
	}
}

// A file saved before the stop isn't fetched or saved again.
func TestWaitingKeptFile(t *testing.T) {
	f, vs, files, held := waitingFile(t)
	a, err := files.Save(attachment.Attachment{Operator: "me", Kind: "document", Name: "invoice.pdf", Message: "tg-31"}, strings.NewReader("data"))
	if err != nil {
		t.Fatal(err)
	}
	f.a.Emit(trace.Item{Trace: "me", Type: "telegram.file", Data: map[string]any{"message": "tg-31", "attachment": a.ID, "account": wispUser}})
	f.stop(t, held)
	f.client.files = nil // a download would fail
	f.restart(t, vs, files)
	eventually(t, "both", func() bool { return len(f.a.messages()) == 2 })
	if got, want := f.a.messages()[0].Text, "the invoice\n"+a.Line(); got != want {
		t.Errorf("text %q, want %q", got, want)
	}
}

// reload is a new gateway beside the old one, sharing its claims, as at a
// change of the settings.
func (f *fixture) reload(t *testing.T, vs *voice.Holder, files *attachment.Store) *Gateway {
	t.Helper()
	next := NewGateway(GatewayConfig{Client: f.client, Assistants: f.a, Voice: vs, Attachments: files, claims: f.g.cfg.claims})
	t.Cleanup(next.Close)
	f.a.mu.Lock()
	f.a.g = next
	f.a.mu.Unlock()
	if err := next.Resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	return next
}

// A gateway that replaces another, as at a change of the settings, leaves
// what the old one has in hand, and takes what the old one could not finish.
func TestWaitingOverAReload(t *testing.T) {
	f, vs, files, held := waitingFile(t)
	eventually(t, "both recorded", func() bool { return len(f.a.itemsOf("gateway.inbox")) == 2 })
	f.g.Close()
	next := f.reload(t, vs, files)
	time.Sleep(100 * time.Millisecond)
	if m := f.a.messages(); len(m) != 0 {
		t.Fatalf("taken while the old gateway had them: %+v", m)
	}
	path := filepath.Join(t.TempDir(), "tdlib-file")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.client.mu.Lock()
	f.client.files, f.client.held = map[int32]string{5: path}, nil
	f.client.mu.Unlock()
	close(held) // the old gateway's download fails; the text behind it goes on
	// The new one looks again on its own.
	eventually(t, "the file", func() bool { return len(f.a.messages()) == 2 })
	// What Telegram brings again is not taken twice.
	next.Handle(t.Context(), textMessage(32, samUser, "and pay it"))
	time.Sleep(100 * time.Millisecond)
	if m := f.a.messages(); len(m) != 2 || m[0].ID != "tg-32" || m[1].ID != "tg-31" {
		t.Fatalf("messages %+v", m)
	}
}

func TestWaitingNotTakenIn(t *testing.T) {
	const again = "I restarted before I could take in some of what you sent. Please send it again."
	for _, tc := range []struct {
		name  string
		since func(f *fixture) // what happened while wisp was down
		sent  []string
	}{
		{"too old", func(f *fixture) { f.a.stale = true }, []string{again}},
		{"older than a day", func(f *fixture) { f.a.expired = true }, nil},
		{"deleted", func(f *fixture) { f.client.history = nil }, nil},
		{"another account wrote it", func(f *fixture) {
			for _, it := range f.a.items {
				if it.Type == "gateway.inbox" {
					data(it)["user"] = stranger
				}
			}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, vs, files, held := waitingFile(t)
			f.stop(t, held)
			f.a.mu.Lock()
			f.client.mu.Lock()
			tc.since(f)
			f.client.mu.Unlock()
			f.a.mu.Unlock()
			f.restart(t, vs, files)
			eventually(t, "it closed", func() bool {
				w, _ := f.a.Waiting(t.Context(), "me")
				return len(w) == 0
			})
			f.restart(t, vs, files)
			time.Sleep(100 * time.Millisecond)
			if m := f.a.messages(); len(m) != 0 {
				t.Errorf("messages %+v", m)
			}
			if s := f.client.snapshot().sent; strings.Join(s, "|") != strings.Join(tc.sent, "|") {
				t.Errorf("sent %q, want %q", s, tc.sent)
			}
		})
	}
}

// What reaches a gateway after its Close, before TDLib has closed, is taken
// by the next one, also when its item is written a moment later.
func TestWaitingRefusedByAClosingGateway(t *testing.T) {
	f := newGateway(t, nil)
	late := message(51, map[string]any{"@type": "messageText", "text": map[string]any{"text": "one more"}})
	f.client.mu.Lock()
	f.client.history = map[int64]td.Update{51: late}
	f.client.mu.Unlock()
	f.a.mu.Lock()
	f.a.lag = 200 * time.Millisecond
	f.a.mu.Unlock()
	f.g.Close()
	f.reload(t, nil, nil)
	f.g.Handle(t.Context(), late)
	eventually(t, "it", func() bool { return len(f.a.messages()) == 1 })
}

// fill blocks the operator's inbox and fills it; the returned func lets it
// run out.
func fill(g *Gateway) func() {
	release, started := make(chan struct{}), make(chan struct{})
	g.inbox("me", func() { close(started); <-release })
	<-started
	for range 256 {
		g.inbox("me", func() {})
	}
	return func() {
		close(release)
		done := make(chan struct{})
		for {
			time.Sleep(10 * time.Millisecond)
			if g.inbox("me", func() { close(done) }) {
				<-done
				return
			}
		}
	}
}

// What the gateway in use has no room for is not read again at once, or it
// would go round: the next look takes it.
func TestWaitingFullInbox(t *testing.T) {
	f := newGateway(t, nil)
	m := message(52, map[string]any{"@type": "messageText", "text": map[string]any{"text": "busy"}})
	f.client.mu.Lock()
	f.client.history = map[int64]td.Update{52: m}
	f.client.mu.Unlock()
	time.Sleep(100 * time.Millisecond) // the first look is over
	drain := fill(f.g)
	f.g.Handle(t.Context(), m)
	time.Sleep(lookAfter + 200*time.Millisecond)
	if n := len(f.a.itemsOf("gateway.inbox")); n != 1 {
		t.Fatalf("%d items: tried again at once", n)
	}
	drain()
	if err := f.g.Resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it", func() bool { return len(f.a.messages()) == 1 })
}

// The request to send it again that finds no room is made at the next look.
func TestWaitingAskRefused(t *testing.T) {
	f, _, _, held := waitingFile(t)
	f.stop(t, held)
	f.a.mu.Lock()
	f.a.stale = true
	f.a.mu.Unlock()
	g := NewGateway(GatewayConfig{Client: f.client, Assistants: f.a})
	t.Cleanup(g.Close)
	drain := fill(g)
	if err := g.Resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	drain()
	if err := g.Resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the request", func() bool { return len(f.client.snapshot().sent) == 1 })
}

// Message ids belong to wisp's account: the same id on another one is another
// message.
func TestWaitingAccounts(t *testing.T) {
	f := newGateway(t, nil)
	f.g.Handle(t.Context(), textMessage(71, samUser, "to the first"))
	eventually(t, "the first", func() bool { return len(f.a.messages()) == 1 })
	f.client.mu.Lock()
	f.client.account = wispUser + 1
	f.client.mu.Unlock()
	f.g.Handle(t.Context(), textMessage(71, samUser, "to the second"))
	eventually(t, "the second", func() bool { return len(f.a.messages()) == 2 })
}

// An open message of another account is never read; one recorded before wisp
// knew its account can't be read safely, so it is asked for again.
func TestWaitingOtherAccount(t *testing.T) {
	const again = "I restarted before I could take in some of what you sent. Please send it again."
	for _, tc := range []struct {
		name          string
		before, after int64
		sent          []string
		open          int
	}{
		{"another account", wispUser, wispUser + 1, nil, 0},
		{"not known when it came", 0, wispUser, []string{again}, 0},
		{"not known now", wispUser, 0, nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, vs, files, held := waitingFile(t)
			f.stop(t, held)
			items := f.a.itemsOf("gateway.inbox")
			f.a.mu.Lock()
			for _, it := range items {
				data(it)["account"] = tc.before
			}
			f.a.mu.Unlock()
			f.client.mu.Lock()
			f.client.account = tc.after
			f.client.mu.Unlock()
			f.restart(t, vs, files)
			time.Sleep(200 * time.Millisecond)
			if m := f.a.messages(); len(m) != 0 {
				t.Errorf("messages %+v", m)
			}
			if s := f.client.snapshot().sent; strings.Join(s, "|") != strings.Join(tc.sent, "|") {
				t.Errorf("sent %q, want %q", s, tc.sent)
			}
			if w, _ := f.a.Waiting(t.Context(), "me"); len(w) != tc.open {
				t.Errorf("open %+v, want %d", w, tc.open)
			}
		})
	}
}

// A message read again that holds nothing to take is asked for again, once.
func TestWaitingNothingToTake(t *testing.T) {
	f, vs, files, held := waitingFile(t)
	f.stop(t, held)
	f.client.mu.Lock()
	f.client.history[31] = message(31, map[string]any{"@type": "messageExpiredDocument"})
	f.client.mu.Unlock()
	f.restart(t, vs, files)
	eventually(t, "it closed", func() bool {
		w, _ := f.a.Waiting(t.Context(), "me")
		return len(w) == 0
	})
	f.restart(t, vs, files)
	time.Sleep(100 * time.Millisecond)
	if s := f.client.snapshot().sent; len(s) != 1 || !strings.Contains(s[0], "send it again") {
		t.Errorf("sent %q", s)
	}
}
