package telegram

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech"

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
	// Configured are the operators of the setup, also those whose assistant
	// isn't running: their messages are not a stranger's.
	Configured() []persona.Operator
	// Ready says the setup is loaded, so Configured has its operators.
	Ready() bool
	// Starting says the operator's assistant is at its first attempt to
	// start: what is said waits for it, a call can't.
	Starting(operator string) bool
	// FirstResume is closed once what the assistants were answering when they
	// last stopped has been given to them again; nil when there is none.
	FirstResume() <-chan struct{}
	// Missed are the ids of user's messages that were let go before their
	// account was found, and that they were not told of.
	Missed(ctx context.Context, user int64) ([]int64, error)
	// Down says the operator's assistant failed to start.
	Down(operator string) bool
	Message(ctx context.Context, operator string, m front.Msg) (front.Output, error)
	SetLive(ctx context.Context, operator, source string, active bool) (front.Output, error)
	// Greeted tells the Front what a call's greeting said.
	Greeted(ctx context.Context, operator, source, text string) error
	// Greetings are the persona's lines for greeting a call.
	Greetings(operator string) []string
	Emit(it trace.Item)
	// CallHome delivers what a call nobody answered was to say to d.Home.
	CallHome(ctx context.Context, operator string, d front.Delivery, turn string) error
	// Waiting are the operator's received messages not taken in yet.
	Waiting(ctx context.Context, operator string) ([]front.Waiting, error)
	// SentNote is the brain's note that the message sent to the operator from
	// wisp's account carried (telegram.note); empty when none is recorded.
	SentNote(ctx context.Context, operator string, account int64, message string) (string, error)
}

// itemNote is the item of a sent message that carried a brain's note.
const itemNote = "telegram.note"

// Errors a delivery can fail with; the live assistants then use the
// source's text companion.
var (
	ErrNoVoiceNotes = errors.New("telegram: voice notes can't be sent (text to speech is off or down)")
	ErrNoCall       = errors.New("telegram: no call is going")
	ErrNotResolved  = errors.New("telegram: the operator's Telegram account is not known")
)

// errMaybeSent marks a failed delivery of which something may have gone out.
var errMaybeSent = errors.New("telegram: part of it may have been sent")

// NotSent says that a delivery that failed with err sent nothing: the
// gateway gave up before TDLib was asked, or TDLib refused it. Any other error
// may have come after the message was queued.
func NotSent(err error) bool {
	if errors.Is(err, errMaybeSent) {
		return false
	}
	// TDLib drops what was waiting with 500 as it closes, and with 401 when
	// that is for a log-out.
	var refused *td.Error
	return errors.Is(err, ErrNotResolved) || errors.Is(err, ErrNoVoiceNotes) || errors.Is(err, td.ErrNotSent) ||
		errors.As(err, &refused) && refused.Code != 500 && refused.Code != 401
}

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
	// KeepVoice, when set, keeps a voice note for the iOS app, sent or got, and
	// says how items name it; nil when it isn't kept. It takes a few seconds at
	// most, whatever goes wrong.
	KeepVoice func(ctx context.Context, operator string, v VoiceNote) *front.File
	// claims are the received messages this process has taken on; a
	// gateway that replaces another shares them. Nil: its own.
	claims *claims
	// Outbox holds the voice notes being sent until TDLib has uploaded
	// them; empty: a temporary directory.
	Outbox string
	Log    *slog.Logger
	Now    func() time.Time
}

// VoiceNote is a voice note as Telegram has it.
type VoiceNote struct {
	OGG      []byte
	Seconds  int
	Waveform string // Telegram's 100 levels of 5 bits, base64; empty when it has none
	Message  string // the id of the message it came in; empty for one sent
}

func (g *Gateway) keepVoice(ctx context.Context, operator string, v VoiceNote) *front.File {
	if g.cfg.KeepVoice == nil {
		return nil
	}
	return g.cfg.KeepVoice(ctx, operator, v)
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
	// declined is each operator's last call declined with startingLine.
	declined map[string]int32
	// sending: messages TDLib has queued and not yet confirmed or failed,
	// by their temporary id. early are the verdicts that came before their
	// message was noted here. The ids are the account's: a new login forgets
	// both.
	sending map[sentID]queued
	early   map[sentID]verdict
	closed  bool
	// shut says that Close has closed the inboxes too: it ends the calls first.
	shut bool
	// closing is closed by Close: nothing waits for the assistants then.
	closing chan struct{}
	// down are the operators whose assistant had failed to start at the last
	// Resolve: their calls are declined.
	down map[int64]bool
	// found says the last Resolve found every operator's account.
	found bool
	// resolving has room for one: the Service holds it from a Resolve until
	// its result is stored, as one that began before a change of the setup
	// must not end after the one that began after it.
	resolving chan struct{}
	// told is when an operator was last told their message can't be answered.
	told map[string]time.Time

	// gate is held while a message or call is taken, so that what was held
	// goes first; it guards what follows.
	gate sync.Mutex
	// holding: messages are held: no Resolve has finished, or what a stop left
	// waiting is not yet read again, and the limit has not passed.
	holding bool
	// known says the accounts are found, while messages are still held behind
	// what a stop left: calls are not.
	known      bool
	held       []td.Update
	heldBy     map[int64]int // how many of held are each sender's
	expiry     *time.Timer
	overflowed bool
}

// sentID names a queued message: its temporary id is the chat's own.
type sentID struct{ chat, id int64 }

// queued is a sent message waiting for TDLib's verdict.
type queued struct {
	op, turn, source, kind string
	note                   string // the brain's note it carries, if any
	// receipt is told when it has been sent; nil: nobody waits for that.
	receipt *receipt
}

// fate is who hears what became of a text; the zero value is nobody.
type fate struct{ arrived, lost func() }

// fateOf tells of d, which goes out on source.
func fateOf(d front.Delivery, source string) fate {
	return fate{func() { d.Arrived(source) }, d.NotSent}
}

// receipt says that a delivery has arrived, once Telegram has all the messages
// its text went out in, or that it is lost when one of them fails. When nothing
// more is heard of one it says neither.
type receipt struct {
	left atomic.Int32
	gone atomic.Bool
	fate
}

// receiptOf is the receipt of a text that goes out in that many messages; nil
// when nobody waits for it.
func receiptOf(f fate, messages int) *receipt {
	if f.arrived == nil {
		return nil
	}
	r := &receipt{fate: f}
	r.left.Store(int32(messages)) //nolint:gosec // a text's parts are few
	return r
}

func (r *receipt) sent() {
	if r != nil && r.left.Add(-1) == 0 {
		r.arrived()
	}
}

func (r *receipt) failed() {
	if r != nil && !r.gone.Swap(true) {
		r.lost()
	}
}

// NewGateway returns a Gateway; Resolve finds the operators' accounts, and
// until it has, messages and calls are held.
func NewGateway(cfg GatewayConfig) *Gateway {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.claims == nil {
		cfg.claims = &claims{}
	}
	return &Gateway{cfg: cfg, byUser: map[int64]persona.Operator{}, userOf: map[string]int64{}, allowed: map[int64]bool{},
		inboxes: map[string]chan func(){}, calls: map[int32]*call{}, byOp: map[string]*call{}, declined: map[string]int32{}, sending: map[sentID]queued{},
		early: map[sentID]verdict{}, told: map[string]time.Time{}, holding: true, resolving: make(chan struct{}, 1), closing: make(chan struct{})}
}

// Channel is the sources' channel the gateway serves.
func (g *Gateway) Channel() string { return "telegram" }

// Resolve finds the operators' and the allowed people's user ids; it
// reports those it could not find.
func (g *Gateway) Resolve(ctx context.Context) error {
	var errs []error
	// Before the setup is loaded there are no operators to find: that is not
	// having found them. Asked before Configured, which may only then be full.
	ready := g.cfg.Assistants.Ready()
	byUser, userOf, allowed := map[int64]persona.Operator{}, map[string]int64{}, map[int64]bool{}
	down := map[int64]bool{}
	for _, o := range g.cfg.Assistants.Configured() {
		if o.Telegram == "" {
			continue
		}
		p, err := ParsePeer(o.Telegram)
		if err == nil {
			var id int64
			if id, err = g.cfg.Client.Resolve(ctx, p); err == nil {
				byUser[id], userOf[o.ID] = o, id
				down[id] = g.cfg.Assistants.Down(o.ID)
				continue
			}
		}
		errs = append(errs, fmt.Errorf("telegram: operator %s (%s): %w", o.ID, o.Telegram, err))
	}
	found := len(errs) == 0 && ready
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
	rctx := context.WithoutCancel(ctx)
	g.gate.Lock()
	g.mu.Lock()
	g.byUser, g.userOf, g.allowed, g.found, g.down = byUser, userOf, allowed, found, down
	closed, holding := g.closed, g.holding
	if !closed && !holding {
		g.cfg.claims.watch(g, func() { g.recoverAll(rctx) })
	}
	g.mu.Unlock()
	first := !closed && holding && ready && !g.known
	if first {
		g.known = true
		g.unholdCalls(rctx)
	}
	g.gate.Unlock()
	switch {
	case first:
		g.afterResume(rctx)
	case !closed && !holding:
		g.tellMissed(rctx)
		// What a stop left waiting.
		go g.recoverAll(rctx)
	}
	return errors.Join(errs...)
}

// readWait is how long Resolve waits for what a stop left to be read, so that
// it is usually in place when Resolve returns.
const readWait = 2 * time.Second

// afterResume takes in what a stop left waiting, then what is held, once the
// assistants have given again what they were answering at the stop: that is
// older than both. It does not wait for that here, as they may in turn wait
// for Resolve to return.
func (g *Gateway) afterResume(ctx context.Context) {
	resumed := g.cfg.Assistants.FirstResume()
	wait := time.Duration(0)
	if resumed != nil {
		select {
		case <-resumed:
			resumed = nil
		default:
		}
	}
	if resumed == nil {
		wait = readWait
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resumed != nil {
			// A slow first start is waited out: nothing can be answered before
			// it, and after it what was cut goes first.
			for waiting := true; waiting; {
				select {
				case <-resumed:
					waiting = false
				case <-time.After(holdFor):
					if waiting = g.starting(); !waiting {
						g.cfg.Log.Warn("telegram: the assistants are long in giving again what they were answering; not waiting any more")
					}
				case <-g.closing:
					return
				}
			}
		}
		// The gateway in use from here on: what another one releases while this
		// one reads is looked for by this one.
		g.mu.Lock()
		if !g.closed {
			g.cfg.claims.watch(g, func() { g.recoverAll(ctx) })
		}
		g.mu.Unlock()
		g.recoverAll(ctx)
		g.gate.Lock()
		closed := g.stopping()
		if !closed {
			if g.holding {
				g.unhold(ctx, true)
			}
		}
		g.gate.Unlock()
		if !closed {
			g.tellMissed(ctx)
		}
	}()
	if wait > 0 {
		select {
		case <-done:
		case <-time.After(wait):
		}
	}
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

// starting says an operator's assistant is still starting for the first time.
func (g *Gateway) starting() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, o := range g.byUser {
		if g.cfg.Assistants.Starting(o.ID) {
			return true
		}
	}
	return false
}

// Knows says the operator's account has been found, so they can be reached.
func (g *Gateway) Knows(operator string) bool {
	_, ok := g.userID(operator)
	return ok
}

// inbox runs an operator's input in order, one at a time; false when f was
// not taken, as the gateway is closed or the inbox full.
func (g *Gateway) inbox(operator string, f func()) bool { return g.enqueue(operator, f, false) }

// lastInput is inbox for what a call leaves as it ends: a closing gateway
// takes it until it has ended its calls.
func (g *Gateway) lastInput(operator string, f func()) bool { return g.enqueue(operator, f, true) }

func (g *Gateway) enqueue(operator string, f func(), last bool) bool {
	g.mu.Lock()
	if g.shut || g.closed && !last {
		g.mu.Unlock()
		return false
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
	// Close closes the inboxes under g.mu, so the send happens under it too.
	// It doesn't block: a full inbox drops the input.
	sent := true
	select {
	case ch <- f:
	default:
		sent = false
	}
	g.mu.Unlock()
	if !sent {
		g.cfg.Log.Warn("telegram: inbox full; input dropped", "operator", operator)
	}
	return sent
}

func (g *Gateway) emit(operator, span, source, typ string, data map[string]any) {
	g.emitAt(g.cfg.Now(), operator, span, source, typ, data)
}

func (g *Gateway) emitAt(now time.Time, operator, span, source, typ string, data map[string]any) {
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
	case "updateNewMessage", "updateCall":
		g.gated(ctx, u)
	default:
		g.dispatch(ctx, u)
	}
}

func (g *Gateway) dispatch(ctx context.Context, u td.Update) {
	switch u.Type {
	case "updateNewMessage":
		g.message(ctx, u.Raw, nil)
	case "updateCall":
		if c, ok := td.CallOf(u); ok {
			g.callUpdate(ctx, c)
		}
	case "updateMessageSendSucceeded", "updateMessageSendFailed":
		g.sent(u)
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
		Date     int64    `json:"date"` // when it was sent, in Unix seconds
		Outgoing bool     `json:"is_outgoing"`
		Sender   struct {
			Type   string   `json:"@type"`
			UserID td.Int64 `json:"user_id"`
		} `json:"sender_id"`
		Content incomingContent `json:"content"`
		ReplyTo *incomingReply  `json:"reply_to"`
		Forward *struct{}       `json:"forward_info"` // set when it was forwarded
	} `json:"message"`
}

// incomingReply is what a message was sent as a reply to.
type incomingReply struct {
	Type      string   `json:"@type"`
	ChatID    td.Int64 `json:"chat_id"`
	MessageID td.Int64 `json:"message_id"`
}

// sentNoteWait bounds the look into the items for a sent message's note: it is
// made in TDLib's update loop, which calls' signalling also goes through.
const sentNoteWait = 2 * time.Second

// replyTo is front.Msg.ReplyTo of a message: the note carried by the message
// it replies to, from memory or else from the items, or else that message's id,
// which answers nothing. A reply to something outside this chat (another chat's
// message, a story) is one too.
func (g *Gateway) replyTo(ctx context.Context, in *incoming, k claim) string {
	r := in.Message.ReplyTo
	if r == nil {
		return ""
	}
	if r.Type != "messageReplyToMessage" || r.ChatID != in.Message.ChatID || r.MessageID == 0 {
		return "tg-elsewhere"
	}
	k.message = messageID(int64(r.MessageID))
	if note := g.cfg.claims.note(k); note != "" {
		return note
	}
	if k.account != 0 {
		ctx, cancel := context.WithTimeout(ctx, sentNoteWait)
		defer cancel()
		note, err := g.cfg.Assistants.SentNote(ctx, k.operator, k.account, k.message)
		if err != nil {
			g.cfg.Log.Warn("telegram: look up what a reply answers", "operator", k.operator, "message", k.message, "err", err)
		} else if note != "" {
			return note
		}
	}
	return k.message
}

// messageID is a Telegram message's id as the assistants know it.
func messageID(id int64) string { return "tg-" + strconv.FormatInt(id, 10) }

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
		Duration int     `json:"duration"`
		Waveform string  `json:"waveform"` // base64
		Voice    td.File `json:"voice"`
	} `json:"voice_note"`
}

// private says the message is of a private chat (chat id = the user's id) and
// not wisp's own: the only ones taken.
func (in *incoming) private() bool {
	m := in.Message
	return !m.Outgoing && m.Sender.Type == "messageSenderUser" && m.ChatID == m.Sender.UserID
}

// message takes one received message; again is set when it was received
// before and is read anew. True: it was read anew, is claimed and holds
// nothing to take.
func (g *Gateway) message(ctx context.Context, raw json.RawMessage, again *front.Waiting) bool {
	var in incoming
	if err := json.Unmarshal(raw, &in); err != nil {
		return false
	}
	m := in.Message
	if !in.private() {
		return false
	}
	user := int64(m.Sender.UserID)
	op, ok := g.operator(user)
	if !ok {
		g.ignored(user, int64(m.ID), m.Content.Type)
		return false
	}
	id := messageID(int64(m.ID))
	sent := g.written(m.Date)
	at := sent
	k := claim{operator: op.ID, message: id}
	if again != nil {
		k.account = again.Account
	} else {
		k.account = g.cfg.Client.Account()
	}
	if !g.cfg.claims.take(k) {
		return false // already in hand
	}
	// Looked up as it is received: TDLib tells a sent message's lasting id
	// before anything that replies to it.
	reply := g.replyTo(ctx, &in, k)
	switch m.Content.Type {
	case "messageText":
		if again == nil {
			g.received(op, id, SourceChat, "text", m.Content.Text.Text)
		}
		g.take(k, user, SourceChat, "text", func() bool {
			return g.say(ctx, op, front.Msg{ID: id, Source: SourceChat, Text: m.Content.Text.Text, At: at, ReplyTo: reply, Forwarded: m.Forward != nil}, sent)
		})
	case "messageVoiceNote":
		if again == nil {
			g.emit(op.ID, "", SourceVoice, "telegram.message", map[string]any{"direction": "in", "kind": "voice", "message": int64(m.ID),
				"duration_s": m.Content.VoiceNote.Duration})
		}
		file, note := m.Content.VoiceNote.Voice, VoiceNote{Seconds: m.Content.VoiceNote.Duration, Waveform: m.Content.VoiceNote.Waveform, Message: id}
		at = at.Add(-time.Duration(m.Content.VoiceNote.Duration) * time.Second) // when they began to speak
		g.take(k, user, SourceVoice, "voice", func() bool {
			return g.voiceNote(ctx, op, front.Msg{ID: id, Source: SourceVoice, At: at, ReplyTo: reply, Forwarded: m.Forward != nil}, sent, file, note)
		})
	default:
		text := m.Content.Caption.Text
		if again == nil {
			g.received(op, id, SourceChat, "file", text)
		}
		kind, file, ok := m.Content.file()
		if !ok || g.cfg.Attachments == nil {
			if text == "" {
				return again != nil
			}
			g.take(k, user, SourceChat, "file", func() bool {
				return g.say(ctx, op, front.Msg{ID: id, Source: SourceChat, Text: text, At: at, ReplyTo: reply, Forwarded: m.Forward != nil}, sent)
			})
			return false
		}
		g.take(k, user, SourceChat, "file", func() bool {
			a, line, ok := g.kept(op, again)
			if !ok {
				if a, line, ok = g.keep(ctx, op, k, kind, file); !ok {
					return false
				}
			}
			msg := front.Msg{ID: id, Source: SourceChat, Text: strings.TrimSpace(text + "\n" + line), At: at, ReplyTo: reply, Forwarded: m.Forward != nil}
			if a.ID != "" {
				msg.Said, msg.Files = strings.TrimSpace(text), []front.File{front.FileOf(a)}
			}
			return g.say(ctx, op, msg, sent)
		})
	}
	return false
}

// written is when a message was sent: by Telegram's clock, or now when that
// is missing or ahead of ours. The gateway may get it much later.
func (g *Gateway) written(date int64) time.Time {
	now := g.cfg.Now()
	if at := time.Unix(date, 0); date > 0 && at.Before(now) {
		return at
	}
	return now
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

// keep downloads a file into the attachments and returns it with the line
// naming it in the message, or only one saying why it isn't there; false when a
// stop cut the download.
func (g *Gateway) keep(ctx context.Context, op persona.Operator, k claim, kind string, f fileRef) (attachment.Attachment, string, bool) {
	if f.size > attachment.MaxSize {
		g.problem(op.ID, SourceChat, "file not kept", fmt.Errorf("%s: %w", attachment.HumanSize(f.size), attachment.ErrTooLarge))
		return attachment.Attachment{}, fmt.Sprintf("[%s: %s, too large to keep]", kind, attachment.HumanSize(f.size)), true
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a, err := g.download(ctx, op, k.message, kind, f)
	if err != nil {
		if g.stopping() {
			return attachment.Attachment{}, "", false
		}
		g.problem(op.ID, SourceChat, "file not kept", err)
		return attachment.Attachment{}, fmt.Sprintf("[%s: could not be downloaded]", kind), true
	}
	g.emit(op.ID, "", SourceChat, "telegram.file", map[string]any{"message": k.message, "account": k.account, "attachment": a.ID, "kind": kind,
		"name": a.Name, "mime": a.MIME, "size": a.Size})
	return a, a.Line(), true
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

// say gives a message to the assistants; false when nobody took it and the
// operator was not told, so it is still to be taken in. The message was sent at
// sent.
func (g *Gateway) say(ctx context.Context, op persona.Operator, m front.Msg, sent time.Time) bool {
	out, err := g.cfg.Assistants.Message(ctx, op.ID, m)
	if err == nil {
		g.mu.Lock()
		delete(g.told, op.ID)
		g.mu.Unlock()
		return true
	}
	g.problem(op.ID, m.Source, "the assistant failed", err)
	switch {
	case errors.Is(err, apperr.ErrUnavailable): // shut down
		return false
	case len(out.Deliveries) > 0:
		// The operator has the failed turn's own line, delivered like any
		// answer.
		return true
	case errors.Is(err, context.Canceled):
		// A stop cut the turn: the Front has the message, and answers it
		// after the restart.
		return true
	}
	line, ok := g.excuse(ctx, op, sent)
	if ok {
		// The iOS app shows it as not taken (docs/ios-app.md, "Rows from other
		// channels").
		g.emit(op.ID, "", m.Source, front.ItemUntaken, front.UntakenData(m, line))
	}
	return ok
}

// What the operator is told when nobody took their message. One line covers
// what was sent before it went out, and excuseSlack after, for excuseEvery: one
// who sends again, as it asks, is answered again.
const (
	excuseLine  = "I can't answer right now. Please send it again later."
	excuseEvery = time.Minute
	excuseSlack = 5 * time.Second
)

// excuse tells the operator their message, sent at sent, can't be answered, and
// returns the line, empty when an earlier one covers it; false when the line
// could not be sent.
func (g *Gateway) excuse(ctx context.Context, op persona.Operator, sent time.Time) (string, bool) {
	g.mu.Lock()
	at, ok := g.told[op.ID]
	g.mu.Unlock()
	if ok && g.cfg.Now().Sub(at) < excuseEvery && !sent.After(at.Add(excuseSlack)) {
		return "", true
	}
	if !g.tell(ctx, op, excuseLine) {
		return "", false
	}
	g.mu.Lock()
	g.told[op.ID] = g.cfg.Now()
	g.mu.Unlock()
	return excuseLine, true
}

func (g *Gateway) problem(operator, source, what string, err error) {
	g.cfg.Log.Warn("telegram: "+what, "operator", operator, "err", err)
	g.emit(operator, "", source, "telegram.problem", map[string]any{"what": what, "error": err.Error()})
}

// Voice notes: the longest one heard, and the biggest file read.
const (
	maxVoiceNote     = 10 * time.Minute
	maxVoiceNoteFile = 20 << 20
	// hearRate is the rate a voice note is decoded at for speech to text.
	hearRate = 16000
	// outboxKeep is how long a sent voice note's file stays for TDLib's
	// upload.
	outboxKeep = time.Hour
)

// voiceNote hears a voice note, sent at sent, and passes it on: m is its message
// but for the words, note what is known of it before file is read. When it can't
// be heard the operator is told in the chat.
// False: a stop cut it, or the line could not be sent, so it is still to be
// taken in.
func (g *Gateway) voiceNote(ctx context.Context, op persona.Operator, m front.Msg, sent time.Time, file td.File, note VoiceNote) bool {
	unheard := func(reason, line string) bool {
		if !g.tell(ctx, op, line) {
			return false
		}
		data := map[string]any{"id": m.ID, "at": m.At, "reason": reason, "line": line}
		if len(m.Files) > 0 {
			data["files"] = m.Files
		}
		g.emit(op.ID, "", SourceVoice, front.ItemUnheard, data)
		return true
	}
	svc := g.cfg.Voice.Get()
	if svc == nil || !svc.CanHear() {
		text := "I can't listen to voice notes right now. Send me a text instead."
		if svc != nil && svc.Status().STT.State != voice.StateOff {
			text = svc.Settings().SystemLine(voice.LineSTTDown)
		}
		if g.stopping() {
			return false
		}
		g.problem(op.ID, SourceVoice, "voice note not heard", errors.New("speech to text is off or down"))
		return unheard(front.UnheardUnavailable, text)
	}
	pcm, ogg, err := g.fetchVoice(ctx, file)
	if err != nil {
		if g.stopping() {
			return false
		}
		g.problem(op.ID, SourceVoice, "voice note not heard", err)
		return unheard(front.UnheardUnreadable, "I couldn't open that voice note. Could you send it again, or type it?")
	}
	note.OGG = ogg
	if f := g.keepVoice(ctx, op.ID, note); f != nil {
		m.Files = []front.File{*f}
	}
	h, err := svc.Hear(ctx, voice.Target{Operator: op.ID, Source: SourceVoice, Sink: g.sink()}, pcm)
	if err != nil {
		if g.stopping() {
			return false
		}
		return unheard(front.UnheardUnavailable, svc.Settings().SystemLine(voice.LineSTTDown))
	}
	if strings.TrimSpace(h.Text) == "" {
		return unheard(front.UnheardEmpty, "I couldn't make out any words in that voice note.")
	}
	m.Text, m.Said = h.Text, h.Text
	return g.say(ctx, op, m, sent)
}

// tell sends the operator a line of the gateway's own in the chat; false when
// it certainly did not go out.
func (g *Gateway) tell(ctx context.Context, op persona.Operator, text string) bool {
	err := g.send(ctx, op, SourceChat, "", "", text, fate{})
	if err == nil {
		return true
	}
	g.problem(op.ID, SourceChat, "send", err)
	return !NotSent(err) && !g.stopping()
}

// fetchVoice downloads and decodes a voice note; ogg is the file.
func (g *Gateway) fetchVoice(ctx context.Context, file td.File) (pcm audio.PCM, ogg []byte, err error) {
	if max(file.Size, file.Expected) > maxVoiceNoteFile {
		return audio.PCM{}, nil, fmt.Errorf("the voice note is over %d MiB", maxVoiceNoteFile>>20)
	}
	dctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	path, err := g.cfg.Client.Download(dctx, file.ID)
	if err != nil {
		return audio.PCM{}, nil, fmt.Errorf("download: %w", err)
	}
	f, err := os.Open(path) //nolint:gosec // TDLib's own file
	if err != nil {
		return audio.PCM{}, nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxVoiceNoteFile+1))
	if err != nil {
		return audio.PCM{}, nil, err
	}
	if len(b) > maxVoiceNoteFile {
		return audio.PCM{}, nil, fmt.Errorf("the voice note is over %d MiB", maxVoiceNoteFile>>20)
	}
	pcm, err = oggopus.Decode(b, oggopus.WithRate(hearRate), oggopus.WithMaxDuration(maxVoiceNote))
	if err != nil {
		return audio.PCM{}, nil, fmt.Errorf("decode: %w", err)
	}
	return pcm, b, nil
}

// sendVoice speaks text and sends it as a voice note, with the text, its
// audio tags taken out, as the caption.
func (g *Gateway) sendVoice(ctx context.Context, op persona.Operator, turn, note string, n int, text string, f fate) error {
	svc := g.cfg.Voice.Get()
	if svc == nil || !svc.CanSpeak() {
		return ErrNoVoiceNotes
	}
	user, ok := g.userID(op.ID)
	if !ok {
		return ErrNotResolved
	}
	sp, err := svc.Speak(ctx, voice.Target{Operator: op.ID, Source: SourceVoice, Span: turn, Sink: g.sink()}, text)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoVoiceNotes, err)
	}
	vn, err := oggopus.EncodeVoiceNote(voice.Louder(sp.Line.Audio, svc.Settings().Gain()))
	if err != nil {
		return fmt.Errorf("telegram: encode the voice note: %w", err)
	}
	path, err := g.outbox(vn.OGG)
	if err != nil {
		return err
	}
	id, err := g.cfg.Client.SendVoiceNote(ctx, user, td.VoiceNote{Path: path, Duration: vn.Duration, Waveform: vn.Waveform},
		speech.StripTags(text))
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	if note != "" {
		g.queued(user, id, queued{op: op.ID, turn: turn, source: SourceVoice, kind: "voice", note: note, receipt: receiptOf(f, 1)})
	}
	data := map[string]any{"direction": "out", "kind": "voice", "message": id,
		"duration_s": vn.Duration, "chars": len([]rune(text)), "cached": sp.Cached, "n": n}
	// The app shows it with its audio, once that is kept.
	if f := g.keepVoice(ctx, op.ID, VoiceNote{OGG: vn.OGG, Seconds: vn.Duration, Waveform: base64.StdEncoding.EncodeToString(vn.Waveform)}); f != nil {
		data["attachment"], data["size"] = f.ID, f.Size
		if f.Waveform != "" {
			data["waveform"] = f.Waveform
		}
	}
	g.emit(op.ID, turn, SourceVoice, "telegram.message", data)
	return nil
}

// outbox writes a voice note for TDLib to upload, and removes the ones
// older than outboxKeep (uploaded long since).
func (g *Gateway) outbox(ogg []byte) (string, error) {
	dir := g.cfg.Outbox
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "wisp-telegram-outbox")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if info, err := e.Info(); err == nil && g.cfg.Now().Sub(info.ModTime()) > outboxKeep {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	f, err := os.CreateTemp(dir, "voice-*.ogg")
	if err != nil {
		return "", err
	}
	if _, err := f.Write(ogg); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return f.Name(), nil
}

// Deliver sends one delivery to the operator.
func (g *Gateway) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	note := ""
	if d.Note {
		note = d.Re
	}
	f := fateOf(d, d.Target)
	switch d.Target {
	case SourceChat:
		if len(d.Files) > 0 {
			return g.sendFiles(ctx, op, turn, note, d.Text, d.Files, f)
		}
		return g.send(ctx, op, SourceChat, turn, note, d.Text, f)
	case SourceVoice:
		return g.sendVoice(ctx, op, turn, note, d.N, d.Text, f)
	case SourceCall, SourceVideoCall:
		g.mu.Lock()
		c := g.byOp[op.ID]
		g.mu.Unlock()
		if c != nil {
			return c.say(ctx, turn, d.Text, f.arrived)
		}
		if d.Kind == front.KindCall {
			return g.dial(ctx, op, note, d, turn)
		}
		return ErrNoCall
	}
	return fmt.Errorf("telegram: unknown source %q", d.Target)
}

// Hangup ends the operator's call once what is playing in it has been
// heard: the Front's goodbye.
func (g *Gateway) Hangup(_ context.Context, op persona.Operator, source, _ string) error {
	if source != SourceCall && source != SourceVideoCall {
		return fmt.Errorf("telegram: %q is not a call", source)
	}
	g.mu.Lock()
	c := g.byOp[op.ID]
	g.mu.Unlock()
	if c == nil {
		return ErrNoCall
	}
	go c.hangupAfterPlaying("the assistant hung up") //nolint:gosec // on the call's own context: it outlives the turn that asked
	return nil
}

// send sends text to the operator's chat; note is the brain's note it
// carries, if any, and f hears what became of it.
func (g *Gateway) send(ctx context.Context, op persona.Operator, source, turn, note, text string, f fate) error {
	user, ok := g.userID(op.ID)
	if !ok {
		return ErrNotResolved
	}
	parts := splitText(text, maxTextUnits)
	all := receiptOf(f, len(parts))
	for i, part := range parts {
		id, err := g.cfg.Client.SendText(ctx, user, part)
		if err != nil {
			if i > 0 {
				err = fmt.Errorf("%w: %w", errMaybeSent, err)
			}
			return err
		}
		g.queued(user, id, queued{op: op.ID, turn: turn, source: source, kind: "text", note: note, receipt: all})
		data := map[string]any{"direction": "out", "kind": "text", "message": id, "chars": len([]rune(part))}
		if len(parts) > 1 {
			data["part"], data["parts"] = i+1, len(parts)
		}
		g.emit(op.ID, turn, source, "telegram.message", data)
	}
	return nil
}

// queued notes a message TDLib has accepted, to take its verdict.
func (g *Gateway) queued(chat, id int64, q queued) {
	if id == 0 {
		return
	}
	k := sentID{chat, id}
	g.mu.Lock()
	v, came := g.early[k]
	if came {
		delete(g.early, k)
	} else {
		if len(g.sending) >= maxSending { // verdicts that never came: forget them
			clear(g.sending)
		}
		g.sending[k] = q
	}
	g.mu.Unlock()
	if came {
		g.settle(q, v)
	}
}

// newLogin forgets what is waited for: temporary ids start again with a new
// login, also of the same account. Not at the log-out, during which failures
// are still reported.
func (g *Gateway) newLogin() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.sending)
	clear(g.early)
}

// maxSending bounds the messages waiting for TDLib's verdict, and the
// verdicts waiting for their message.
const maxSending = 1000

// sendResult is updateMessageSendSucceeded or updateMessageSendFailed.
type sendResult struct {
	Message struct {
		ID     td.Int64 `json:"id"`
		ChatID td.Int64 `json:"chat_id"`
	} `json:"message"`
	OldID td.Int64 `json:"old_message_id"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	ErrorCode    int    `json:"error_code"`    // older TDLib
	ErrorMessage string `json:"error_message"` // older TDLib
}

// verdict is what TDLib said of a queued message.
type verdict struct {
	sendResult
	failed bool
}

// sent takes TDLib's verdict on a queued message. One that comes before the
// send has returned is kept for queued.
func (g *Gateway) sent(u td.Update) {
	v := verdict{failed: u.Type == "updateMessageSendFailed"}
	if err := json.Unmarshal(u.Raw, &v.sendResult); err != nil {
		return
	}
	k := sentID{int64(v.Message.ChatID), int64(v.OldID)}
	g.mu.Lock()
	q, ok := g.sending[k]
	if ok {
		delete(g.sending, k)
	} else {
		// Also the messages nothing is noted of stay here, until there are
		// too many.
		if len(g.early) >= maxSending {
			clear(g.early)
		}
		g.early[k] = v
	}
	g.mu.Unlock()
	if ok {
		g.settle(q, v)
	}
}

// settle records what became of a queued message. A failure is logged and
// recorded (telegram.problem), since the message was recorded as sent when it
// was queued.
func (g *Gateway) settle(q queued, v verdict) {
	if !v.failed {
		q.receipt.sent()
		// The message has its lasting id now: the one a reply will name. It is
		// recorded too, for after a restart.
		if q.note == "" || v.Message.ID == 0 {
			return
		}
		account, message := g.cfg.Client.Account(), messageID(int64(v.Message.ID))
		g.cfg.claims.carried(claim{account, q.op, message}, q.note)
		if account != 0 {
			g.emit(q.op, q.turn, q.source, itemNote, map[string]any{"message": message, "account": account, "note": q.note})
		}
		return
	}
	q.receipt.failed()
	code, msg := v.ErrorCode, v.ErrorMessage
	if v.Error != nil {
		code, msg = v.Error.Code, v.Error.Message
	}
	g.cfg.Log.Warn("telegram: a message was not sent", "operator", q.op, "kind", q.kind, "message", int64(v.OldID), "code", code, "err", msg)
	g.emit(q.op, q.turn, q.source, "telegram.problem", map[string]any{"problem": "not sent", "kind": q.kind,
		"message": int64(v.OldID), "code": code, "error": msg})
}

// Telegram's limits for a file sent: a photo's size (larger ones go as
// documents) and a caption's length (a longer text goes first, on its own).
const (
	maxPhoto   = 10 << 20
	maxCaption = 1024
)

// sendFiles sends files to the operator's chat, the text as the caption of
// a single file or on its own before several; then hears what became of the text.
func (g *Gateway) sendFiles(ctx context.Context, op persona.Operator, turn, note, text string, files []attachment.Attachment, then fate) error {
	if g.cfg.Attachments == nil {
		return errors.New("telegram: files are off")
	}
	user, ok := g.userID(op.ID)
	if !ok {
		return ErrNotResolved
	}
	caption := ""
	if len(files) == 1 && len([]rune(text)) <= maxCaption {
		caption, text = text, ""
	}
	maybe := false // something of it may have gone out
	if strings.TrimSpace(text) != "" {
		if err := g.send(ctx, op, SourceChat, turn, note, text, then); err != nil {
			return err
		}
		maybe = true
	}
	var errs []error
	for _, f := range files {
		a, path, err := g.cfg.Attachments.Path(op.ID, f.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("telegram: file %s: %w", f.ID, err))
			continue
		}
		photo := a.Kind == "photo" && a.MIME != "image/gif" && a.Size <= maxPhoto
		id, err := g.cfg.Client.SendFile(ctx, user, path, photo, caption)
		if err != nil {
			maybe = maybe || !NotSent(err)
			errs = append(errs, fmt.Errorf("telegram: send %s: %w", a.Name, err))
			continue
		}
		maybe = true
		kind := "document"
		if photo {
			kind = "photo"
		}
		if note != "" { // the caption, or a file beside the text
			q := queued{op: op.ID, turn: turn, source: SourceChat, kind: kind, note: note}
			if caption != "" {
				q.receipt = receiptOf(then, 1)
			}
			g.queued(user, id, q)
		}
		g.emit(op.ID, turn, SourceChat, "telegram.message", map[string]any{"direction": "out", "kind": kind, "message": id,
			"attachment": a.ID, "size": a.Size, "chars": len([]rune(caption))})
		caption = ""
	}
	if maybe && len(errs) > 0 {
		errs = append(errs, errMaybeSent)
	}
	return errors.Join(errs...)
}

// Close ends the calls and stops taking input.
func (g *Gateway) Close() {
	g.mu.Lock()
	if !g.closed {
		close(g.closing)
	}
	g.closed = true
	calls := make([]*call, 0, len(g.calls))
	for _, c := range g.calls {
		calls = append(calls, c)
	}
	g.mu.Unlock()
	// What is still held can't be taken any more: record that it came.
	g.gate.Lock()
	if g.holding {
		g.unhold(context.Background(), false)
	}
	g.gate.Unlock()
	for _, c := range calls {
		c.hangup(context.Background(), "the server is stopping")
		<-c.over // also when something else is ending it
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shut = true
	for _, ch := range g.inboxes {
		close(ch)
	}
	g.inboxes = map[string]chan func(){}
}

// fold is a short form of a text for logs.
func fold(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}
