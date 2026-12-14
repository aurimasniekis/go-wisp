package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// Sources the gateway serves.
const (
	SourceChat      = "telegram_chat"
	SourceVoice     = "telegram_voice"
	SourceCall      = "telegram_call"
	SourceVideoCall = "telegram_video_call"
)

// traceGateway is the trace of items about people who are not operators.
const traceGateway = "telegram"

// Assistants are the live assistants the gateway feeds (live.Manager).
type Assistants interface {
	Operators() []persona.Operator
	Message(ctx context.Context, operator string, m front.Msg) (front.Output, error)
	SetLive(ctx context.Context, operator, source string, active bool) (front.Output, error)
	Emit(it trace.Item)
}

// Errors a delivery can fail with; the live assistants then use the
// source's text companion.
var (
	ErrNoVoiceNotes = errors.New("telegram: voice notes can't be sent yet (no Ogg Opus encoder in this build)")
	ErrNoCall       = errors.New("telegram: no call is going")
	ErrNotResolved  = errors.New("telegram: the operator's Telegram account is not known")
)

// GatewayConfig configures a Gateway.
type GatewayConfig struct {
	Settings   Settings
	Client     Client
	Calls      Calls // nil: calls are off
	Assistants Assistants
	Voice      *voice.Holder
	// Attachments keeps the files operators send; nil passes on only their
	// captions.
	Attachments *attachment.Store
	Log         *slog.Logger
	Now         func() time.Time
}

// Gateway is the Telegram gateway.
type Gateway struct {
	cfg GatewayConfig

	mu      sync.Mutex
	byUser  map[int64]persona.Operator // resolved operators
	userOf  map[string]int64           // operator id → user id
	allowed map[int64]bool
	inboxes map[string]chan func()
	calls   map[int32]*call
	byOp    map[string]*call // the operator's current call
	closed  bool
}

// NewGateway returns a Gateway; Resolve finds the operators' accounts.
func NewGateway(cfg GatewayConfig) *Gateway {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Gateway{cfg: cfg, byUser: map[int64]persona.Operator{}, userOf: map[string]int64{}, allowed: map[int64]bool{},
		inboxes: map[string]chan func(){}, calls: map[int32]*call{}, byOp: map[string]*call{}}
}

// Channel is the sources' channel the gateway serves.
func (g *Gateway) Channel() string { return "telegram" }

// Resolve finds the operators' and the allowed people's user ids; it
// reports those it could not find.
func (g *Gateway) Resolve(ctx context.Context) error {
	var errs []error
	byUser, userOf, allowed := map[int64]persona.Operator{}, map[string]int64{}, map[int64]bool{}
	for _, o := range g.cfg.Assistants.Operators() {
		if o.Telegram == "" {
			continue
		}
		p, err := ParsePeer(o.Telegram)
		if err == nil {
			var id int64
			if id, err = g.cfg.Client.Resolve(ctx, p); err == nil {
				byUser[id], userOf[o.ID] = o, id
				continue
			}
		}
		errs = append(errs, fmt.Errorf("telegram: operator %s (%s): %w", o.ID, o.Telegram, err))
	}
	for _, a := range g.cfg.Settings.Allow {
		p, err := ParsePeer(a)
		if err == nil {
			var id int64
			if id, err = g.cfg.Client.Resolve(ctx, p); err == nil {
				allowed[id] = true
				continue
			}
		}
		errs = append(errs, fmt.Errorf("telegram: allow %s: %w", a, err))
	}
	g.mu.Lock()
	g.byUser, g.userOf, g.allowed = byUser, userOf, allowed
	g.mu.Unlock()
	return errors.Join(errs...)
}

func (g *Gateway) operator(userID int64) (persona.Operator, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	o, ok := g.byUser[userID]
	return o, ok
}

func (g *Gateway) userID(operator string) (int64, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id, ok := g.userOf[operator]
	return id, ok
}

// inbox runs an operator's input in order, one at a time.
func (g *Gateway) inbox(operator string, f func()) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	ch, ok := g.inboxes[operator]
	if !ok {
		ch = make(chan func(), 256)
		g.inboxes[operator] = ch
		go func() {
			for f := range ch {
				f()
			}
		}()
	}
	g.mu.Unlock()
	select {
	case ch <- f:
	default:
		g.cfg.Log.Warn("telegram: inbox full; input dropped", "operator", operator)
	}
}

func (g *Gateway) emit(operator, span, source, typ string, data map[string]any) {
	now := g.cfg.Now()
	if operator == "" {
		operator = traceGateway
	}
	g.cfg.Assistants.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: operator, Span: span, Source: source,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "telegram"}, Type: typ, Data: data})
}

func (g *Gateway) sink() trace.Sink { return sinkFunc(g.cfg.Assistants.Emit) }

type sinkFunc func(trace.Item)

func (f sinkFunc) Emit(it trace.Item) { f(it) }

// Handle takes one TDLib update.
func (g *Gateway) Handle(ctx context.Context, u td.Update) {
	switch u.Type {
	case "updateNewMessage":
		g.message(ctx, u.Raw)
	case "updateCall":
		if c, ok := td.CallOf(u); ok {
			g.callUpdate(ctx, c)
		}
	case "updateNewCallSignalingData":
		if s, ok := td.CallSignalOf(u); ok {
			g.mu.Lock()
			c := g.calls[s.CallID]
			g.mu.Unlock()
			if c != nil {
				c.signal(s.Data)
			}
		}
	}
}

type incoming struct {
	Message struct {
		ID       td.Int64 `json:"id"`
		ChatID   td.Int64 `json:"chat_id"`
		Outgoing bool     `json:"is_outgoing"`
		Sender   struct {
			Type   string   `json:"@type"`
			UserID td.Int64 `json:"user_id"`
		} `json:"sender_id"`
		Content incomingContent `json:"content"`
	} `json:"message"`
}

// incomingContent is a message's content.
type incomingContent struct {
	Type string `json:"@type"`
	Text struct {
		Text string `json:"text"`
	} `json:"text"`
	Caption struct {
		Text string `json:"text"`
	} `json:"caption"`
	Photo struct {
		Sizes []struct {
			Photo td.File `json:"photo"`
		} `json:"sizes"`
	} `json:"photo"`
	Document  mediaFile `json:"document"`
	Audio     mediaFile `json:"audio"`
	Video     mediaFile `json:"video"`
	Animation mediaFile `json:"animation"`
	VoiceNote struct {
		Duration int `json:"duration"`
	} `json:"voice_note"`
}

func (g *Gateway) message(ctx context.Context, raw json.RawMessage) {
	var in incoming
	if err := json.Unmarshal(raw, &in); err != nil {
		return
	}
	m := in.Message
	// Only private chats (chat id = the user's id), and not our own.
	if m.Outgoing || m.Sender.Type != "messageSenderUser" || m.ChatID != m.Sender.UserID {
		return
	}
	user := int64(m.Sender.UserID)
	op, ok := g.operator(user)
	if !ok {
		g.mu.Lock()
		allowed := g.allowed[user]
		g.mu.Unlock()
		why := "not an operator"
		if allowed {
			why = "allowed, but only operators are answered for now"
		}
		g.emit("", "", SourceChat, "telegram.ignored", map[string]any{"user": user, "kind": m.Content.Type, "why": why})
		return
	}
	id := "tg-" + strconv.FormatInt(int64(m.ID), 10)
	switch m.Content.Type {
	case "messageText":
		g.received(op, id, SourceChat, "text", m.Content.Text.Text)
		g.inbox(op.ID, func() {
			g.say(ctx, op, front.Msg{ID: id, Source: SourceChat, Text: m.Content.Text.Text, At: g.cfg.Now()})
		})
	case "messageVoiceNote":
		g.emit(op.ID, "", SourceVoice, "telegram.message", map[string]any{"direction": "in", "kind": "voice", "message": int64(m.ID),
			"duration_s": m.Content.VoiceNote.Duration})
		g.inbox(op.ID, func() { g.voiceNote(ctx, op, id) })
	default:
		text := m.Content.Caption.Text
		g.received(op, id, SourceChat, "file", text)
		kind, file, ok := m.Content.file()
		if !ok || g.cfg.Attachments == nil {
			if text != "" {
				g.inbox(op.ID, func() { g.say(ctx, op, front.Msg{ID: id, Source: SourceChat, Text: text, At: g.cfg.Now()}) })
			}
			return
		}
		g.inbox(op.ID, func() {
			line := g.keep(ctx, op, id, kind, file)
			g.say(ctx, op, front.Msg{ID: id, Source: SourceChat, Text: strings.TrimSpace(text + "\n" + line), At: g.cfg.Now()})
		})
	}
}

// mediaFile is a document, an audio, a video or an animation.
type mediaFile struct {
	Name string `json:"file_name"`
	MIME string `json:"mime_type"`
	// One of these is the file, by the content's type.
	Document  td.File `json:"document"`
	Audio     td.File `json:"audio"`
	Video     td.File `json:"video"`
	Animation td.File `json:"animation"`
}

type fileRef struct {
	id         int32
	size       int64
	name, mime string
}

// file picks a message's file: the largest photo size, or the media's.
func (c incomingContent) file() (string, fileRef, bool) {
	switch c.Type {
	case "messagePhoto":
		if n := len(c.Photo.Sizes); n > 0 {
			f := c.Photo.Sizes[n-1].Photo
			return "photo", fileRef{id: f.ID, size: max(f.Size, f.Expected), mime: "image/jpeg"}, true
		}
	case "messageDocument":
		return "document", c.Document.ref(c.Document.Document), true
	case "messageAudio":
		return "audio", c.Audio.ref(c.Audio.Audio), true
	case "messageVideo":
		return "video", c.Video.ref(c.Video.Video), true
	case "messageAnimation":
		return "animation", c.Animation.ref(c.Animation.Animation), true
	}
	return "", fileRef{}, false
}

func (m mediaFile) ref(f td.File) fileRef {
	return fileRef{id: f.ID, size: max(f.Size, f.Expected), name: m.Name, mime: m.MIME}
}

// keep downloads a file into the attachments and returns the line naming
// it in the message, or one saying why it isn't there.
func (g *Gateway) keep(ctx context.Context, op persona.Operator, id, kind string, f fileRef) string {
	if f.size > attachment.MaxSize {
		g.problem(op.ID, SourceChat, "file not kept", fmt.Errorf("%s: %w", attachment.HumanSize(f.size), attachment.ErrTooLarge))
		return fmt.Sprintf("[%s: %s, too large to keep]", kind, attachment.HumanSize(f.size))
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a, err := g.download(ctx, op, id, kind, f)
	if err != nil {
		g.problem(op.ID, SourceChat, "file not kept", err)
		return fmt.Sprintf("[%s: could not be downloaded]", kind)
	}
	g.emit(op.ID, "", SourceChat, "telegram.file", map[string]any{"message": id, "attachment": a.ID, "kind": kind,
		"name": a.Name, "mime": a.MIME, "size": a.Size})
	return a.Line()
}

func (g *Gateway) download(ctx context.Context, op persona.Operator, id, kind string, f fileRef) (attachment.Attachment, error) {
	path, err := g.cfg.Client.Download(ctx, f.id)
	if err != nil {
		return attachment.Attachment{}, err
	}
	r, err := os.Open(path) //nolint:gosec // TDLib's own file
	if err != nil {
		return attachment.Attachment{}, err
	}
	defer r.Close()
	name := f.name
	if name == "" && kind != "photo" {
		name = filepath.Base(path)
	}
	return g.cfg.Attachments.Save(attachment.Attachment{Operator: op.ID, Kind: kind, Name: name, MIME: f.mime,
		Source: SourceChat, Message: id}, r)
}

func (g *Gateway) received(op persona.Operator, id, source, kind, text string) {
	g.emit(op.ID, "", source, "telegram.message", map[string]any{"direction": "in", "kind": kind, "message": id, "chars": len([]rune(text))})
}

func (g *Gateway) say(ctx context.Context, op persona.Operator, m front.Msg) {
	if _, err := g.cfg.Assistants.Message(ctx, op.ID, m); err != nil {
		g.problem(op.ID, m.Source, "the assistant failed", err)
	}
}

func (g *Gateway) problem(operator, source, what string, err error) {
	g.cfg.Log.Warn("telegram: "+what, "operator", operator, "err", err)
	g.emit(operator, "", source, "telegram.problem", map[string]any{"what": what, "error": err.Error()})
}

// voiceNote answers a voice note. Decoding Ogg Opus waits for go-x
// audio/oggopus: until then, and when speech to text is down, the operator
// is told in the chat.
func (g *Gateway) voiceNote(ctx context.Context, op persona.Operator, id string) {
	text := "I can't listen to voice notes yet. Send me a text instead."
	if svc := g.cfg.Voice.Get(); svc != nil && !svc.CanHear() && svc.Status().STT.State != voice.StateOff {
		text = svc.Settings().SystemLine(voice.LineSTTDown)
	}
	g.problem(op.ID, SourceVoice, "voice note not heard", errors.New("voice notes can't be decoded yet (no Ogg Opus decoder in this build)"))
	if err := g.send(ctx, op, SourceChat, "", text); err != nil {
		g.problem(op.ID, SourceChat, "send", err)
	}
}

// Deliver sends one delivery to the operator.
func (g *Gateway) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	switch d.Target {
	case SourceChat:
		return g.send(ctx, op, SourceChat, turn, d.Text)
	case SourceVoice:
		return ErrNoVoiceNotes
	case SourceCall, SourceVideoCall:
		g.mu.Lock()
		c := g.byOp[op.ID]
		g.mu.Unlock()
		if c != nil {
			return c.say(ctx, turn, d.Text)
		}
		if d.Kind == front.KindCall {
			return g.dial(ctx, op, d.Text)
		}
		return ErrNoCall
	}
	return fmt.Errorf("telegram: unknown source %q", d.Target)
}

func (g *Gateway) send(ctx context.Context, op persona.Operator, source, turn, text string) error {
	user, ok := g.userID(op.ID)
	if !ok {
		return ErrNotResolved
	}
	id, err := g.cfg.Client.SendText(ctx, user, text)
	if err != nil {
		return err
	}
	g.emit(op.ID, turn, source, "telegram.message", map[string]any{"direction": "out", "kind": "text", "message": id,
		"chars": len([]rune(text))})
	return nil
}

// Close ends the calls and stops taking input.
func (g *Gateway) Close() {
	g.mu.Lock()
	g.closed = true
	calls := make([]*call, 0, len(g.calls))
	for _, c := range g.calls {
		calls = append(calls, c)
	}
	for _, ch := range g.inboxes {
		close(ch)
	}
	g.inboxes = map[string]chan func(){}
	g.mu.Unlock()
	for _, c := range calls {
		c.hangup(context.Background(), "the server is stopping")
	}
}

// fold is a short form of a text for logs.
func fold(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}
