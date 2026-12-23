package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/telegram/ntg"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	"github.com/aurimasniekis/go-wisp/migrations"
)

const (
	samUser   int64 = 1001
	stranger  int64 = 2002
	wispUser  int64 = 9001
	testCall  int32 = 7
	waitLimit       = 5 * time.Second
)

// --- fakes ---

type fakeClient struct {
	mu        sync.Mutex
	sent      []string
	created   []int64
	accepted  []int32
	discarded []int32
	signals   int
	files     map[int32]string // id → path, for Download
	voices    []td.VoiceNote
	history   map[int64]td.Update     // for Message
	held      map[int32]chan struct{} // Download of these waits, then fails
	account   int64                   // wisp's own, as Account gives it
	refuse    error                   // SendText fails with it
	read      func(id int64) error    // Message fails with what it says
	onSend    func(id int64)          // runs before SendText returns
	failFrom  int                     // texts and files fail with failWith from this send on
	failWith  error
	sends     int
}

// fails says whether this send is one that fails; the caller holds mu.
func (f *fakeClient) fails() bool {
	f.sends++
	return f.failFrom > 0 && f.sends >= f.failFrom
}

func (f *fakeClient) Account() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.account
}

func (f *fakeClient) Message(_ context.Context, user, id int64) (json.RawMessage, error) {
	f.mu.Lock()
	read := f.read
	f.mu.Unlock()
	if read != nil {
		if err := read(id); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.history[id]
	if !ok || user != samUser {
		return nil, &td.Error{Code: 404, Message: "Not Found"}
	}
	var v struct {
		Message json.RawMessage `json:"message"`
	}
	err := json.Unmarshal(u.Raw, &v)
	return v.Message, err
}

func (f *fakeClient) SendText(_ context.Context, user int64, text string) (int64, error) {
	f.mu.Lock()
	if user != samUser {
		f.mu.Unlock()
		return 0, errors.New("wrong user")
	}
	if f.refuse != nil {
		f.mu.Unlock()
		return 0, f.refuse
	}
	if f.fails() {
		f.mu.Unlock()
		return 0, f.failWith
	}
	f.sent = append(f.sent, text)
	id, then := int64(len(f.sent)), f.onSend
	f.mu.Unlock()
	if then != nil {
		then(id)
	}
	return id, nil
}

func (f *fakeClient) SendVoiceNote(_ context.Context, user int64, v td.VoiceNote, caption string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if user != samUser {
		return 0, errors.New("wrong user")
	}
	f.voices = append(f.voices, v)
	f.sent = append(f.sent, "voice: "+caption)
	return int64(len(f.sent)), nil
}

func (f *fakeClient) SendFile(_ context.Context, user int64, path string, photo bool, caption string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if user != samUser {
		return 0, errors.New("wrong user")
	}
	if f.fails() {
		return 0, f.failWith
	}
	kind := "document"
	if photo {
		kind = "photo"
	}
	f.sent = append(f.sent, fmt.Sprintf("%s %s: %s", kind, filepath.Base(path), caption))
	return int64(len(f.sent)), nil
}

func (f *fakeClient) Download(_ context.Context, id int32) (string, error) {
	f.mu.Lock()
	held := f.held[id]
	f.mu.Unlock()
	if held != nil {
		<-held
		return "", errors.New("TDLib is closed")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.files[id]
	if !ok {
		return "", errors.New("no such file")
	}
	return p, nil
}

func (f *fakeClient) Resolve(_ context.Context, p Peer) (int64, error) {
	switch p.Username {
	case "sam_example":
		return samUser, nil
	case "friend_one":
		return 3003, nil
	}
	return 0, errors.New("no such user")
}

func (f *fakeClient) CreateCall(_ context.Context, user int64) (int32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, user)
	return testCall, nil
}

func (f *fakeClient) AcceptCall(_ context.Context, id int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accepted = append(f.accepted, id)
	return nil
}

func (f *fakeClient) DiscardCall(_ context.Context, id int32, _ td.Discard) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discarded = append(f.discarded, id)
	return nil
}

func (f *fakeClient) SendCallSignalingData(context.Context, int32, []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals++
	return nil
}

func (f *fakeClient) snapshot() fakeClient {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fakeClient{sent: append([]string(nil), f.sent...), created: append([]int64(nil), f.created...),
		accepted: append([]int32(nil), f.accepted...), discarded: append([]int32(nil), f.discarded...), signals: f.signals,
		voices: append([]td.VoiceNote(nil), f.voices...)}
}

type fakeMedia struct {
	mu      sync.Mutex
	ev      MediaEvents
	ready   bool
	sent    int
	loud    int // frames that were not silence
	closed  bool
	signals int
}

func (m *fakeMedia) Connect(td.Ready, bool) error {
	m.mu.Lock()
	m.ready = true
	m.mu.Unlock()
	return nil
}
func (m *fakeMedia) Signal([]byte) error { m.mu.Lock(); m.signals++; m.mu.Unlock(); return nil }
func (m *fakeMedia) Close() error        { m.mu.Lock(); m.closed = true; m.mu.Unlock(); return nil }
func (m *fakeMedia) Send(f []int16) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(f) != FrameSize {
		return fmt.Errorf("frame of %d samples", len(f))
	}
	m.sent++
	for _, s := range f {
		if s != 0 {
			m.loud++
			break
		}
	}
	return nil
}

func (m *fakeMedia) loudFrames() int { m.mu.Lock(); defer m.mu.Unlock(); return m.loud }

type fakeCalls struct {
	mu    sync.Mutex
	media *fakeMedia
}

func (f *fakeCalls) Protocol() td.CallProtocol { return td.CallProtocol{MinLayer: 92, MaxLayer: 92} }
func (f *fakeCalls) Open(_ int64, ev MediaEvents) (Media, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.media = &fakeMedia{ev: ev}
	return f.media, nil
}

func (f *fakeCalls) get() *fakeMedia { f.mu.Lock(); defer f.mu.Unlock(); return f.media }

// assistants answers every message on a source with a reply on it, through
// the gateway, as the live assistants would.
type assistants struct {
	mu       sync.Mutex
	g        *Gateway
	msgs     []front.Msg
	live     []bool
	greeted  []string
	greeting []string
	items    []trace.Item
	home     []front.Delivery // CallHome's
	reply    func(m front.Msg) string
	fail     error
	lag      time.Duration // items are written in the background: how late
	down     bool          // the assistant failed to start
	stale    bool          // what waits is too old
	expired  bool          // or even older
	noteErr  error         // SentNote fails with it
	noteWait time.Duration // how long SentNote was last given
	unready  bool          // the setup is not loaded
	starting bool          // the assistant's first start is under way
	resumed  chan struct{} // FirstResume's; nil: nothing was cut
}

func (a *assistants) Ready() bool { a.mu.Lock(); defer a.mu.Unlock(); return !a.unready }

func (a *assistants) Starting(string) bool { a.mu.Lock(); defer a.mu.Unlock(); return a.starting }

func (a *assistants) FirstResume() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.resumed
}

// Missed is live.Manager's, over the recorded items.
func (a *assistants) Missed(_ context.Context, user int64) (ids []int64, _ error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	told := map[any]bool{}
	for _, it := range a.items {
		if it.Type == itemMissed && data(it)["user"] == user {
			told[data(it)["message"]] = true
		}
	}
	for _, it := range a.items {
		id, ok := data(it)["message"].(int64)
		if it.Type == "telegram.ignored" && ok && data(it)["user"] == user && !told[id] {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// SentNote is live.Manager's, over the recorded items.
func (a *assistants) SentNote(ctx context.Context, op string, account int64, message string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.noteWait = 0
	if d, ok := ctx.Deadline(); ok {
		a.noteWait = time.Until(d)
	}
	if a.noteErr != nil {
		return "", a.noteErr
	}
	for _, it := range a.items {
		if it.Trace == op && it.Type == itemNote && data(it)["account"] == account && data(it)["message"] == message {
			note, _ := data(it)["note"].(string)
			return note, nil
		}
	}
	return "", nil
}

// Waiting is live.Manager's, over the recorded items.
func (a *assistants) Waiting(_ context.Context, op string) ([]front.Waiting, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	type key struct{ account, message any }
	of := func(it trace.Item, field string) key { return key{data(it)["account"], data(it)[field]} }
	taken, files := map[key]bool{}, map[key]string{}
	byID := map[any]bool{}
	for _, it := range a.items {
		switch {
		case it.Trace != op:
		case it.Type == "operator.message":
			byID[data(it)["id"]] = true
		case it.Type == "gateway.inbox" && data(it)["done"] == true:
			taken[of(it, "message")] = true
		case it.Type == "telegram.file":
			files[of(it, "message")], _ = data(it)["attachment"].(string)
		}
	}
	var out []front.Waiting
	for _, it := range a.items {
		id, k := data(it)["message"], of(it, "message")
		if it.Trace != op || it.Type != "gateway.inbox" || taken[k] || byID[id] || time.Since(it.TS) < a.lag {
			continue
		}
		taken[k] = true
		s, _ := id.(string)
		kind, _ := data(it)["kind"].(string)
		user, _ := data(it)["user"].(int64)
		account, _ := data(it)["account"].(int64)
		out = append(out, front.Waiting{Message: s, Kind: kind, User: user, Account: account,
			Stale: a.stale || a.expired, Expired: a.expired, Attachment: files[k]})
	}
	return out, nil
}

func (a *assistants) Configured() []persona.Operator {
	if !a.Ready() {
		return nil
	}
	return a.Operators()
}

func (a *assistants) Down(string) bool { a.mu.Lock(); defer a.mu.Unlock(); return a.down }

func (a *assistants) Operators() []persona.Operator {
	return []persona.Operator{{ID: "me", Name: "Sam", Telegram: "@sam_example"}, {ID: "other", Name: "Other"}}
}

func (a *assistants) Message(ctx context.Context, op string, m front.Msg) (front.Output, error) {
	a.mu.Lock()
	reply, fail := a.reply, a.fail
	if errors.Is(fail, apperr.ErrUnavailable) || errors.Is(fail, apperr.ErrNotFound) { // refused, not recorded
		a.mu.Unlock()
		return front.Output{}, fail
	}
	a.msgs = append(a.msgs, m)
	a.items = append(a.items, trace.Item{Trace: op, Type: "operator.message", Source: m.Source, Data: map[string]any{"id": m.ID}})
	a.mu.Unlock()
	if reply == nil {
		return front.Output{}, fail
	}
	d := front.Delivery{Kind: front.KindReply, Target: m.Source, Text: reply(m)}
	if err := a.g.Deliver(ctx, a.Operators()[0], d, "turn-x"); err != nil {
		// The live assistants would use the companion.
		d.Target = SourceChat
		return front.Output{}, a.g.Deliver(ctx, a.Operators()[0], d, "turn-x")
	}
	// A failed turn comes back with its delivery and the error, as the
	// Front's does.
	return front.Output{Turn: "turn-x", Deliveries: []front.Delivery{d}}, fail
}

func (a *assistants) SetLive(_ context.Context, _, _ string, active bool) (front.Output, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.live = append(a.live, active)
	return front.Output{}, nil
}

func (a *assistants) Greeted(_ context.Context, _, _, text string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.greeted = append(a.greeted, text)
	return nil
}

func (a *assistants) Greetings(string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.greeting
}

func (a *assistants) CallHome(_ context.Context, _ string, d front.Delivery, _ string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.home = append(a.home, d)
	return nil
}

func (a *assistants) Emit(it trace.Item) { a.mu.Lock(); a.items = append(a.items, it); a.mu.Unlock() }

func (a *assistants) itemsOf(typ string) []trace.Item {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []trace.Item
	for _, it := range a.items {
		if it.Type == typ {
			out = append(out, it)
		}
	}
	return out
}

func (a *assistants) messages() []front.Msg {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]front.Msg(nil), a.msgs...)
}

func (a *assistants) lives() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]bool(nil), a.live...)
}

func data(it trace.Item) map[string]any { m, _ := it.Data.(map[string]any); return m }

// --- the voice service ---

type noTranscriber struct{}

func (noTranscriber) Transcribe(_ context.Context, pcm audio.PCM) (speech.Transcript, error) {
	providers.mu.Lock()
	defer providers.mu.Unlock()
	if providers.heard == "" {
		return speech.Transcript{}, errors.New("not used")
	}
	providers.heardRate = pcm.Rate
	return speech.Transcript{Text: providers.heard}, nil
}

var providers struct {
	once  sync.Once
	mu    sync.Mutex
	synth *speechtest.Synthesizer
	rec   *speechtest.Recognizer
	// heard is what voice notes transcribe to; empty fails.
	heard     string
	heardRate int
}

func voiceFor(t *testing.T, s voice.Settings, synth *speechtest.Synthesizer, rec *speechtest.Recognizer) *voice.Holder {
	t.Helper()
	providers.once.Do(func() {
		voice.RegisterTTS("tgtest", voice.TTSProvider{Line: func(voice.TTS, string) (speech.Synthesizer, error) {
			providers.mu.Lock()
			defer providers.mu.Unlock()
			return providers.synth, nil
		}})
		voice.RegisterSTT("tgtest", voice.STTProvider{
			Recording: func(voice.STT, string) (speech.Transcriber, error) { return noTranscriber{}, nil },
			Live: func(voice.STT, string) (speech.Recognizer, error) {
				providers.mu.Lock()
				defer providers.mu.Unlock()
				return providers.rec, nil
			}})
	})
	providers.mu.Lock()
	providers.synth, providers.rec, providers.heard = synth, rec, ""
	providers.mu.Unlock()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	as, err := audiostore.New(db, filepath.Join(t.TempDir(), "audio"))
	if err != nil {
		t.Fatal(err)
	}
	svc := voice.New(voice.Config{Settings: s, Lookup: func(string) string { return "k" }, Audio: as, Lines: voice.NewLines(db)})
	h := voice.NewHolder(func(context.Context) (*voice.Service, error) { return svc, nil })
	if err := h.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	return h
}

func ttsOnly() voice.Settings {
	return voice.Settings{TTS: voice.TTS{Provider: "tgtest", Key: "${K}", Voice: "v"}, DownHangup: 50 * time.Millisecond}
}

func both() voice.Settings {
	s := ttsOnly()
	s.STT = voice.STT{Provider: "tgtest", Key: "${K}"}
	return s
}

type fixture struct {
	g      *Gateway
	client *fakeClient
	calls  *fakeCalls
	a      *assistants
}

func newGateway(t *testing.T, vs *voice.Holder) *fixture {
	t.Helper()
	f := &fixture{client: &fakeClient{account: wispUser}, calls: &fakeCalls{}, a: &assistants{}}
	f.g = NewGateway(GatewayConfig{Settings: Settings{GreetAfter: 50 * time.Millisecond, RingTimeout: 100 * time.Millisecond, Allow: []string{"@friend_one"}},
		Client: f.client, Calls: f.calls, Assistants: f.a, Voice: vs})
	f.a.g = f.g
	t.Cleanup(f.g.Close)
	if err := f.g.Resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f
}

func update(typ string, v any) td.Update {
	b, _ := json.Marshal(v)
	return td.Update{Type: typ, Raw: b}
}

func textMessage(id, from int64, text string) td.Update {
	return update("updateNewMessage", map[string]any{"message": map[string]any{"id": id, "chat_id": from,
		"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": from},
		"content":   map[string]any{"@type": "messageText", "text": map[string]any{"text": text}}}})
}

func callUpdate(id int32, user int64, outgoing bool, state any) td.Update {
	return update("updateCall", map[string]any{"call": map[string]any{"id": id, "user_id": user, "is_outgoing": outgoing, "state": state}})
}

var ready = map[string]any{"@type": "callStateReady", "protocol": map[string]any{"@type": "callProtocol", "min_layer": 92, "max_layer": 92,
	"library_versions": []string{"13.0.0"}}, "servers": []any{map[string]any{"id": "1", "ip_address": "192.0.2.1", "port": 443,
	"type": map[string]any{"@type": "callServerTypeTelegramReflector", "peer_tag": "AAE=", "is_tcp": false}}}, "encryption_key": "AAEC", "emojis": []string{}, "allow_p2p": true, "config": "{}"}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// --- tests ---

func TestChat(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	f.a.reply = func(m front.Msg) string { return "You said: " + m.Text }
	ctx := t.Context()

	f.g.Handle(ctx, textMessage(11, samUser, "hello"))
	f.g.Handle(ctx, textMessage(12, stranger, "buy now"))
	eventually(t, "the reply", func() bool { return len(f.client.snapshot().sent) == 1 })
	if s := f.client.snapshot().sent; s[0] != "You said: hello" {
		t.Fatalf("sent %q", s)
	}
	if m := f.a.messages(); len(m) != 1 || m[0].Source != SourceChat || m[0].ID != "tg-11" {
		t.Fatalf("messages %+v", m)
	}
	if ig := f.a.itemsOf("telegram.ignored"); len(ig) != 1 || data(ig[0])["user"] != stranger || ig[0].Trace != "telegram" {
		t.Fatalf("ignored %+v", ig)
	}
	// The reply's item is recorded once the send returns.
	var in, out int
	count := func() bool {
		in, out = 0, 0
		for _, it := range f.a.itemsOf("telegram.message") {
			switch data(it)["direction"] {
			case "in":
				in++
			case "out":
				out++
				if it.Span != "turn-x" {
					t.Errorf("the reply's item is outside its turn: %+v", it)
				}
			}
		}
		return in == 1 && out == 1
	}
	eventually(t, "the message items", count)
	// With text to speech failing, a voice note can't go out: the live assistants fall back to the chat.
	providers.mu.Lock()
	providers.synth.Err = errors.New("quota exceeded")
	providers.mu.Unlock()
	if err := f.g.Deliver(ctx, f.a.Operators()[0], front.Delivery{Target: SourceVoice, Text: "x"}, ""); !errors.Is(err, ErrNoVoiceNotes) {
		t.Fatalf("voice note: %v", err)
	}
	if err := f.g.Deliver(ctx, f.a.Operators()[1], front.Delivery{Target: SourceChat, Text: "x"}, ""); !errors.Is(err, ErrNotResolved) {
		t.Fatalf("unresolved operator: %v", err)
	}
}

// Without Claude Code the Front's line is the one answer: the gateway adds
// none.
func TestChatWithoutClaudeCode(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	f.a.fail = fmt.Errorf("front: start session: %w", headless.ErrNotFound)
	f.a.reply = func(front.Msg) string { return "I didn't do that." }
	f.g.Handle(t.Context(), textMessage(11, samUser, "hello"))
	eventually(t, "the message to be taken in", func() bool {
		return slices.ContainsFunc(f.a.itemsOf("gateway.inbox"), func(it trace.Item) bool { return data(it)["done"] == true })
	})
	if s := f.client.snapshot().sent; len(s) != 1 || s[0] != "I didn't do that." {
		t.Fatalf("sent %q", s)
	}
}

func TestVoiceNoteIn(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	f.g.Handle(t.Context(), update("updateNewMessage", map[string]any{"message": map[string]any{"id": 21, "chat_id": samUser,
		"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": samUser},
		"content":   map[string]any{"@type": "messageVoiceNote", "voice_note": map[string]any{"duration": 3}}}}))
	eventually(t, "the answer in the chat", func() bool { return len(f.client.snapshot().sent) == 1 })
	if s := f.client.snapshot().sent[0]; !strings.Contains(s, "voice notes") {
		t.Fatalf("sent %q", s)
	}
	if len(f.a.itemsOf("telegram.problem")) != 1 {
		t.Fatal("no problem item")
	}
}

// connect walks an incoming call through TDLib's states to connected.
func (f *fixture) connect(t *testing.T) *fakeMedia {
	t.Helper()
	ctx := t.Context()
	before := len(f.client.snapshot().accepted)
	f.g.Handle(ctx, callUpdate(testCall, samUser, false, map[string]any{"@type": "callStatePending"}))
	if a := f.client.snapshot().accepted; len(a) != before+1 {
		t.Fatalf("accepted %v", a)
	}
	f.g.Handle(ctx, callUpdate(testCall, samUser, false, ready))
	m := f.calls.get()
	if m == nil || !m.ready {
		t.Fatal("the media did not connect")
	}
	f.g.Handle(ctx, update("updateNewCallSignalingData", map[string]any{"call_id": testCall, "data": "AAE="}))
	m.ev.Signal([]byte{1})
	m.ev.State(ntg.Connected)
	return m
}

func (f *fixture) callStates() []string {
	var out []string
	for _, it := range f.a.itemsOf("telegram.call") {
		out = append(out, fmt.Sprint(data(it)["state"]))
	}
	return out
}

func TestCallWithoutSpeechToText(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	m := f.connect(t)
	// The system line (a tone: never recorded) plays, then the call ends.
	eventually(t, "the system line", func() bool { return m.loudFrames() > 0 })
	eventually(t, "the hang-up", func() bool { st := f.callStates(); return len(st) > 0 && st[len(st)-1] == "ended" })
	if d := f.client.snapshot().discarded; len(d) != 1 {
		t.Fatalf("discarded %v", d)
	}
	states := f.callStates()
	if strings.Join(states, ",") != "ringing,accepted,connected,degraded,ended" {
		t.Fatalf("call states %v", states)
	}
	ended := f.a.itemsOf("telegram.call")[len(states)-1]
	if data(ended)["reason"] != "speech to text is down" {
		t.Fatalf("ended %+v", data(ended))
	}
	if len(f.a.messages()) != 0 || len(f.a.lives()) != 0 {
		t.Fatal("the assistant was involved in a call it can't hear")
	}
	eventually(t, "the media closed", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.closed })
	if f.client.snapshot().signals == 0 || m.signals == 0 {
		t.Fatal("signalling did not pass")
	}
}

func TestCallConversation(t *testing.T) {
	rec := speechtest.NewRecognizer("tgtest", speechtest.Session{Steps: []speechtest.Step{
		{Event: speech.Event{Kind: speech.SpeechStarted}, AfterWrites: 1},
		{Event: speech.Event{Kind: speech.Final, Text: "is it raining"}, AfterWrites: 2},
	}})
	synth := &speechtest.Synthesizer{Rate: 16000}
	f := newGateway(t, voiceFor(t, both(), synth, rec))
	f.a.reply = func(front.Msg) string { return "No, dry all day." }
	m := f.connect(t)
	for range 3 * recognizerBatch {
		m.ev.Frames(make([]int16, FrameSize))
	}
	eventually(t, "the spoken reply", func() bool { return m.loudFrames() > 0 })
	msgs := f.a.messages()
	if len(msgs) != 1 || msgs[0].Source != SourceCall || msgs[0].Text != "is it raining" {
		t.Fatalf("messages %+v", msgs)
	}
	if got := synth.Texts(); len(got) != 1 || got[0] != "No, dry all day." {
		t.Fatalf("spoke %q", got)
	}
	if l := f.a.lives(); len(l) != 1 || !l[0] {
		t.Fatalf("live %v", l)
	}
	if h := f.a.itemsOf("speech.heard"); len(h) != 1 || h[0].Source != SourceCall || data(h[0])["mode"] != "live" {
		t.Fatalf("heard %+v", h)
	}
	if s := f.a.itemsOf("speech.spoken"); len(s) != 1 || s[0].Span != "turn-x" || data(s[0])["audio"] == "" {
		t.Fatalf("spoken %+v", s)
	}
	// The operator hangs up.
	f.g.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStateDiscarded",
		"reason": map[string]any{"@type": "callDiscardReasonHungUp"}}))
	eventually(t, "not live", func() bool { l := f.a.lives(); return len(l) == 2 && !l[1] })
	if st := f.callStates(); st[len(st)-1] != "ended" {
		t.Fatalf("states %v", st)
	}
	// Another call can come in now.
	if _, busy := f.g.byOp["me"]; busy {
		t.Fatal("the call is still registered")
	}
}

// TestCallGreeting: an incoming call that stays quiet is greeted with one
// of the persona's lines, and the Front is told what it said.
// A gateway that closes during a call, as for a reload, tells the assistants
// that the call has ended.
func TestCloseDuringCall(t *testing.T) {
	rec := speechtest.NewRecognizer("tgtest", speechtest.Session{})
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{Rate: 16000}, rec))
	f.connect(t)
	eventually(t, "live", func() bool { return len(f.a.lives()) == 1 })
	f.g.Close()
	eventually(t, "not live", func() bool { l := f.a.lives(); return len(l) == 2 && !l[1] })
}

// The end of a call that a replaced gateway still has queued leaves a newer
// call's live state alone.
func TestLateEndOfAnOlderCall(t *testing.T) {
	rec := speechtest.NewRecognizer("tgtest", speechtest.Session{}, speechtest.Session{})
	vs := voiceFor(t, both(), &speechtest.Synthesizer{Rate: 16000}, rec)
	f := newGateway(t, vs)
	f.connect(t)
	eventually(t, "live", func() bool { return len(f.a.lives()) == 1 })
	old, block := f.g, make(chan struct{})
	old.inbox("me", func() { <-block })
	old.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStateDiscarded"}))

	f.g = NewGateway(GatewayConfig{Client: f.client, Calls: f.calls, Assistants: f.a, Voice: vs, claims: old.cfg.claims})
	t.Cleanup(f.g.Close)
	f.a.mu.Lock()
	f.a.g = f.g
	f.a.mu.Unlock()
	f.resolve(t)
	f.connect(t)
	eventually(t, "the new call", func() bool { return len(f.a.lives()) == 2 })
	close(block)
	done := make(chan struct{})
	old.inbox("me", func() { close(done) })
	<-done
	if l := f.a.lives(); !slices.Equal(l, []bool{true, true}) {
		t.Errorf("live %v: the newer call goes on", l)
	}
}

func TestCallGreeting(t *testing.T) {
	rec := speechtest.NewRecognizer("tgtest", speechtest.Session{})
	synth := &speechtest.Synthesizer{Rate: 16000}
	f := newGateway(t, voiceFor(t, both(), synth, rec))
	f.a.greeting = []string{"Hey there!"}
	m := f.connect(t)
	eventually(t, "the greeting", func() bool { return m.loudFrames() > 0 })
	if got := synth.Texts(); len(got) != 1 || got[0] != "Hey there!" {
		t.Fatalf("spoke %q", got)
	}
	eventually(t, "the Front told", func() bool {
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		return len(f.a.greeted) == 1 && f.a.greeted[0] == "Hey there!"
	})
	if l := f.a.lives(); len(l) != 1 || !l[0] {
		t.Fatalf("live %v: the call goes live as it connects", l)
	}
	if len(f.a.messages()) != 0 {
		t.Fatal("a greeting is not a turn")
	}
}

// TestCallHangup: the assistant ends the call after its goodbye has played.
func TestCallHangup(t *testing.T) {
	rec := speechtest.NewRecognizer("tgtest", speechtest.Session{})
	synth := &speechtest.Synthesizer{Rate: 16000}
	f := newGateway(t, voiceFor(t, both(), synth, rec))
	m := f.connect(t)
	op := f.a.Operators()[0]
	if err := f.g.Deliver(t.Context(), op, front.Delivery{Kind: front.KindReply, Target: SourceCall, Text: "Bye, drive safe."}, "turn-x"); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Hangup(t.Context(), op, SourceCall, "turn-x"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the hang-up", func() bool { st := f.callStates(); return len(st) > 0 && st[len(st)-1] == "ended" })
	if m.loudFrames() == 0 {
		t.Fatal("hung up before the goodbye played")
	}
	ended := f.a.itemsOf("telegram.call")
	if r := data(ended[len(ended)-1])["reason"]; r != "the assistant hung up" {
		t.Fatalf("reason %v", r)
	}
	if d := f.client.snapshot().discarded; len(d) != 1 {
		t.Fatalf("discarded %v", d)
	}
	if err := f.g.Hangup(t.Context(), op, SourceCall, ""); !errors.Is(err, ErrNoCall) {
		t.Fatalf("no call: %v", err)
	}
}

func TestCallTextToSpeechDown(t *testing.T) {
	rec := speechtest.NewRecognizer("tgtest", speechtest.Session{Steps: []speechtest.Step{
		{Event: speech.Event{Kind: speech.Final, Text: "hello"}, AfterWrites: 1},
	}})
	synth := &speechtest.Synthesizer{Err: speech.ErrUnauthorized}
	f := newGateway(t, voiceFor(t, both(), synth, rec))
	f.a.reply = func(front.Msg) string { return "Hi Sam." }
	m := f.connect(t)
	for range 2 * recognizerBatch {
		m.ev.Frames(make([]int16, FrameSize))
	}
	// The reply can't be spoken: it goes to the chat; the system line plays; the call ends.
	eventually(t, "the reply in the chat", func() bool { s := f.client.snapshot().sent; return len(s) == 1 && s[0] == "Hi Sam." })
	eventually(t, "the hang-up", func() bool { st := f.callStates(); return len(st) > 0 && st[len(st)-1] == "ended" })
	found := false
	for _, it := range f.a.itemsOf("telegram.call") {
		if data(it)["state"] == "degraded" && data(it)["side"] == "tts" {
			found = true
		}
	}
	if !found || m.loudFrames() == 0 {
		t.Fatalf("no tts_down line: %v", f.callStates())
	}
}

func TestStrangerCallAndBusy(t *testing.T) {
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, speechtest.NewRecognizer("tgtest")))
	f.g.Handle(t.Context(), callUpdate(9, stranger, false, map[string]any{"@type": "callStatePending"}))
	if d := f.client.snapshot().discarded; len(d) != 1 || d[0] != 9 {
		t.Fatalf("discarded %v", d)
	}
	if len(f.a.itemsOf("telegram.ignored")) != 1 {
		t.Fatal("not recorded as ignored")
	}
}

func TestDialUnanswered(t *testing.T) {
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, speechtest.NewRecognizer("tgtest")))
	op := f.a.Operators()[0]
	if err := f.g.Deliver(t.Context(), op, front.Delivery{Kind: front.KindCall, Target: SourceCall, Text: "The backup failed."}, "t1"); err != nil {
		t.Fatal(err)
	}
	if c := f.client.snapshot().created; len(c) != 1 || c[0] != samUser {
		t.Fatalf("created %v", c)
	}
	eventually(t, "the line in the chat", func() bool { s := f.client.snapshot().sent; return len(s) == 1 && s[0] == "The backup failed." })
	if st := f.callStates(); strings.Join(st, ",") != "ringing,ended" {
		t.Fatalf("states %v", st)
	}
	// A reply on the call source with no call going fails (the companion takes it).
	if err := f.g.Deliver(t.Context(), op, front.Delivery{Kind: front.KindReply, Target: SourceCall, Text: "x"}, ""); !errors.Is(err, ErrNoCall) {
		t.Fatalf("reply without a call: %v", err)
	}
}

func TestCallsOff(t *testing.T) {
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, nil))
	f.g.cfg.Calls = nil
	f.g.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStatePending"}))
	if d := f.client.snapshot().discarded; len(d) != 1 {
		t.Fatalf("discarded %v", d)
	}
	if st := f.callStates(); len(st) != 1 || st[0] != "declined" {
		t.Fatalf("states %v", st)
	}
}

func TestFiles(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	store := attachment.New(t.TempDir())
	f.g.cfg.Attachments = store
	dl := filepath.Join(t.TempDir(), "tdlib-file")
	if err := os.WriteFile(dl, []byte("%PDF-1.7 fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.client.files = map[int32]string{5: dl, 6: dl}
	ctx := t.Context()
	media := func(id int64, content map[string]any) td.Update {
		return update("updateNewMessage", map[string]any{"message": map[string]any{"id": id, "chat_id": samUser,
			"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": samUser}, "content": content}})
	}
	f.g.Handle(ctx, media(21, map[string]any{"@type": "messageDocument", "caption": map[string]any{"text": "the invoice"},
		"document": map[string]any{"file_name": "invoice.pdf", "mime_type": "application/pdf", "document": map[string]any{"id": 5, "size": 13}}}))
	f.g.Handle(ctx, media(22, map[string]any{"@type": "messagePhoto",
		"photo": map[string]any{"sizes": []any{map[string]any{"photo": map[string]any{"id": 4, "size": 10}}, map[string]any{"photo": map[string]any{"id": 6, "size": 13}}}}}))
	f.g.Handle(ctx, media(23, map[string]any{"@type": "messageVideo",
		"video": map[string]any{"file_name": "big.mp4", "video": map[string]any{"id": 7, "size": attachment.MaxSize + 1}}}))
	eventually(t, "three messages", func() bool { return len(f.a.messages()) == 3 })
	m := f.a.messages()
	if !strings.HasPrefix(m[0].Text, "the invoice\n[document f-") || !strings.HasSuffix(m[0].Text, ": invoice.pdf, 13 B]") {
		t.Errorf("document: %q", m[0].Text)
	}
	if !strings.HasPrefix(m[1].Text, "[photo f-") || !strings.Contains(m[1].Text, ": photo.jpg,") {
		t.Errorf("photo: %q", m[1].Text)
	}
	if m[2].Text != "[video: 20.0 MB, too large to keep]" {
		t.Errorf("too large: %q", m[2].Text)
	}
	files := f.a.itemsOf("telegram.file")
	if len(files) != 2 {
		t.Fatalf("file items %+v", files)
	}
	a, err := store.Get("me", data(files[0])["attachment"].(string))
	if err != nil || a.Name != "invoice.pdf" || a.MIME != "application/pdf" || a.Message != "tg-21" {
		t.Errorf("stored %+v %v", a, err)
	}
	if len(f.a.itemsOf("telegram.problem")) != 1 {
		t.Errorf("problems: %+v", f.a.itemsOf("telegram.problem"))
	}
}

// TestFilesOut: a delivery's files go to the chat, a photo as a photo and
// anything else as a document; one file takes the text as its caption,
// several follow it.
func TestFilesOut(t *testing.T) {
	f := newGateway(t, nil)
	store := attachment.New(t.TempDir())
	f.g.cfg.Attachments = store
	png, err := store.Upload(attachment.Attachment{Operator: "me", Name: "chart.png", Source: "worker"}, strings.NewReader("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := store.Upload(attachment.Attachment{Operator: "me", Name: "report.pdf", Source: "worker"}, strings.NewReader("%PDF-1.7"))
	if err != nil {
		t.Fatal(err)
	}
	op := f.a.Operators()[0]
	if err := f.g.Deliver(t.Context(), op, front.Delivery{Kind: front.KindSend, Target: SourceChat, Text: "Here's the chart.", Files: []attachment.Attachment{png}}, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Deliver(t.Context(), op, front.Delivery{Kind: front.KindSend, Target: SourceChat, Text: "Both files.", Files: []attachment.Attachment{png, pdf}}, "t2"); err != nil {
		t.Fatal(err)
	}
	f.client.mu.Lock()
	sent := f.client.sent
	f.client.mu.Unlock()
	want := []string{"photo chart.png: Here's the chart.", "Both files.", "photo chart.png: ", "document report.pdf: "}
	if fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Errorf("sent %q, want %q", sent, want)
	}
	if n := len(f.a.itemsOf("telegram.message")); n != 4 {
		t.Errorf("%d message items, want 4", n)
	}
}

func TestVoiceNotes(t *testing.T) {
	f := newGateway(t, voiceFor(t, both(), &speechtest.Synthesizer{}, nil))
	f.g.cfg.Outbox = t.TempDir()
	providers.mu.Lock()
	providers.heard = "buy oat milk"
	providers.mu.Unlock()
	tone := audio.PCM{Rate: 48000, Samples: make([]int16, 48000)}
	for i := range tone.Samples {
		tone.Samples[i] = int16(8000 * math.Sin(float64(i)/10))
	}
	ogg, err := oggopus.Encode(tone)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "voice.oga")
	if err := os.WriteFile(path, ogg, 0o600); err != nil {
		t.Fatal(err)
	}
	f.client.files = map[int32]string{9: path}
	ctx := t.Context()
	f.g.Handle(ctx, update("updateNewMessage", map[string]any{"message": map[string]any{"id": 31, "chat_id": samUser,
		"sender_id": map[string]any{"@type": "messageSenderUser", "user_id": samUser},
		"reply_to":  map[string]any{"@type": "messageReplyToMessage", "chat_id": samUser, "message_id": 30},
		"content":   map[string]any{"@type": "messageVoiceNote", "voice_note": map[string]any{"duration": 1, "voice": map[string]any{"id": 9, "size": len(ogg)}}}}}))
	eventually(t, "the transcript", func() bool { return len(f.a.messages()) == 1 })
	if m := f.a.messages()[0]; m.Source != SourceVoice || m.Text != "buy oat milk" || m.ID != "tg-31" || m.ReplyTo != "tg-30" {
		t.Fatalf("message %+v", m)
	}
	providers.mu.Lock()
	rate := providers.heardRate
	providers.mu.Unlock()
	if rate != 16000 {
		t.Errorf("heard at %d Hz", rate)
	}

	// Out: spoken, encoded, sent with the text as its caption.
	if err := f.g.Deliver(ctx, f.a.Operators()[0], front.Delivery{Target: SourceVoice, Text: "[cheerfully] On it."}, "turn-v"); err != nil {
		t.Fatal(err)
	}
	c := f.client.snapshot()
	if len(c.voices) != 1 || c.sent[len(c.sent)-1] != "voice: On it." || c.voices[0].Duration < 1 || len(c.voices[0].Waveform) == 0 {
		t.Fatalf("sent %q %+v", c.sent, c.voices)
	}
	b, err := os.ReadFile(c.voices[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oggopus.Probe(b); err != nil {
		t.Fatalf("not Ogg Opus: %v", err)
	}
	var out bool
	for _, it := range f.a.itemsOf("telegram.message") {
		if d := data(it); d["direction"] == "out" && d["kind"] == "voice" && it.Span == "turn-v" {
			out = true
		}
	}
	if !out {
		t.Error("no voice note item")
	}
}

// TestLongTextAndFailedSend: a text over Telegram's limit goes out in
// pieces, and a message TDLib later fails to send is recorded as a problem.
func TestLongTextAndFailedSend(t *testing.T) {
	f := newGateway(t, voiceFor(t, ttsOnly(), &speechtest.Synthesizer{}, nil))
	ctx := t.Context()
	op := f.a.Operators()[0]
	para := strings.Repeat("Šaltibarščiai 4,50 €; cepelinai 6,90 €. ", 40) // ~1600 characters
	long := para + "\n\n" + para + "\n\n" + para + "\n\n" + para
	if err := f.g.Deliver(ctx, op, front.Delivery{Kind: front.KindSend, Target: SourceChat, Text: long}, "t1"); err != nil {
		t.Fatal(err)
	}
	sent := f.client.snapshot().sent
	if len(sent) < 2 {
		t.Fatalf("sent %d pieces of a %d-character text", len(sent), len([]rune(long)))
	}
	var total int
	for _, s := range sent {
		if units(s) > maxTextUnits || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
			t.Fatalf("piece of %d units: %q…", units(s), s[:40])
		}
		total += len([]rune(s))
	}
	if total < len([]rune(long))-10 {
		t.Fatalf("pieces hold %d of %d characters", total, len([]rune(long)))
	}
	parts := f.a.itemsOf("telegram.message")
	if len(parts) != len(sent) || data(parts[0])["parts"] != len(sent) {
		t.Fatalf("items %+v", parts)
	}

	// TDLib confirms the first and fails the second.
	f.g.Handle(ctx, update("updateMessageSendSucceeded", map[string]any{"old_message_id": 1, "message": map[string]any{"id": 501, "chat_id": samUser}}))
	f.g.Handle(ctx, update("updateMessageSendFailed", map[string]any{"old_message_id": 2, "message": map[string]any{"id": 2, "chat_id": samUser},
		"error": map[string]any{"@type": "error", "code": 400, "message": "MESSAGE_TOO_LONG"}}))
	f.g.Handle(ctx, update("updateMessageSendFailed", map[string]any{"old_message_id": 99, "error": map[string]any{"code": 400, "message": "x"}}))
	probs := f.a.itemsOf("telegram.problem")
	if len(probs) != 1 || data(probs[0])["error"] != "MESSAGE_TOO_LONG" || data(probs[0])["problem"] != "not sent" || probs[0].Span != "t1" {
		t.Fatalf("problems %+v", probs)
	}
}

func TestSplitText(t *testing.T) {
	if got := splitText("short", 10); len(got) != 1 || got[0] != "short" {
		t.Fatalf("short: %q", got)
	}
	got := splitText("one two\n\nthree four five six", 12)
	if len(got) != 3 || got[0] != "one two" || got[1] != "three four" || got[2] != "five six" {
		t.Fatalf("split %q", got)
	}
	// No break at all: cut anyway, emoji (two UTF-16 units) counted as two.
	if got := splitText(strings.Repeat("😀", 5), 4); len(got) != 3 || got[0] != "😀😀" {
		t.Fatalf("emoji %q", got)
	}
}

// TestInboxClosing: input that arrives while the gateway closes is dropped,
// never a send on a closed channel.
func TestInboxClosing(t *testing.T) {
	for range 200 {
		g := NewGateway(GatewayConfig{Assistants: &assistants{}})
		ready := make(chan struct{})
		var once sync.Once
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 500 {
					g.inbox("op", func() { once.Do(func() { close(ready) }) })
				}
			}()
		}
		<-ready
		g.Close()
		wg.Wait()
		if g.inbox("late", func() {}) || len(g.inboxes) != 0 {
			t.Fatal("input after Close opened an inbox")
		}
	}
}
