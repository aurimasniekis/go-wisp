package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sse"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

var errNoChat = apperr.New(apperr.CodeUnavailable, "web chat is off on this server")

// ChatMessage is a line of the web chat.
type ChatMessage = webchat.Message

// ChatSent is a message written, and with wait the answers to it.
type ChatSent struct {
	Message ChatMessage   `json:"message"`
	Replies []ChatMessage `json:"replies,omitempty" doc:"With wait: what the persona answered on this channel"`
}

// restartingLine is what a message cut by a restart is answered with for now.
const restartingLine = "Wisp is restarting; it will answer this when it is back."

// chatWait is how long a send with wait waits for the turn.
const chatWait = 2 * time.Minute

// chat returns the gateway of a source.
func (d *Deps) chat(source string) (*webchat.Gateway, error) {
	if source == "" {
		source = webchat.Source
	}
	g := d.Chats[source]
	if g == nil {
		return nil, errNoChat
	}
	return g, nil
}

// chatOperator checks the operator has a live assistant, starting the
// live assistants on first use.
func (d *Deps) chatOperator(operator string) error {
	if d.Live == nil {
		return errNoChat
	}
	if err := d.Live.Ensure(); err != nil {
		d.Log.Warn("live: start", "err", err)
	}
	if !d.Live.Has(operator) {
		return apperr.New(apperr.CodeNotFound, "operator %q has no live assistant", operator)
	}
	return nil
}

func registerChat(a huma.API, d *Deps) {
	tag := "Chat"
	type listIn struct {
		Operator string `path:"operator"`
		Source   string `query:"source" enum:"web_chat,api" default:"web_chat" doc:"The web chat, or the API channel"`
		After    int64  `query:"after" minimum:"0" doc:"Only messages after this sequence number"`
	}
	huma.Register(a, op("list-chat", http.MethodGet, "/chat/{operator}/messages",
		"The web chat (or the API channel) with an operator's live assistant: what this server keeps", tag),
		func(_ context.Context, in *listIn) (*body[list[ChatMessage]], error) {
			g, err := d.chat(in.Source)
			if err != nil {
				return nil, fail(err)
			}
			msgs, _ := g.Messages(in.Operator, in.After)
			if msgs == nil {
				msgs = []ChatMessage{}
			}
			return &body[list[ChatMessage]]{list[ChatMessage]{Items: msgs}}, nil
		})
	type sayIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Text   string   `json:"text,omitempty" maxLength:"8000" doc:"What to say; may be empty when files are sent"`
			Files  []string `json:"files,omitempty" maxItems:"10" doc:"Files uploaded with upload-attachment (f-...), sent with the text"`
			Source string   `json:"source,omitempty" enum:"web_chat,api" default:"web_chat" doc:"The web chat, or the API channel (terse answers, for programs)"`
			Wait   bool     `json:"wait,omitempty" doc:"Answer after the turn, with what the persona said (up to 2 minutes); otherwise at once, the answers arriving on the stream"`
			Key    string   `json:"key,omitempty" maxLength:"64" doc:"A new random value per message, repeated when it is sent again after a lost answer: the message is then taken once and the first answer given. 409 with other text or files. Forgotten when the turn fails without having started a job, unless a stop cut it, and when wisp restarts. The message's line carries it"`
		}
	}
	huma.Register(a, op("send-chat", http.MethodPost, "/chat/{operator}/messages",
		"Write to an operator's live assistant on web_chat or api", tag),
		func(ctx context.Context, in *sayIn) (*body[ChatSent], error) {
			source := cmp.Or(in.Body.Source, webchat.Source)
			g, err := d.chat(source)
			if err != nil {
				return nil, fail(err)
			}
			if err := d.chatOperator(in.Operator); err != nil {
				return nil, fail(err)
			}
			text, files, err := d.messageFiles(in.Operator, in.Body.Text, in.Body.Files)
			if err != nil {
				return nil, fail(err)
			}
			own, err := d.isOperator(ctx, in.Operator)
			if err != nil {
				return nil, fail(err)
			}
			sent, again, err := g.SaidOnce(in.Operator, in.Body.Key, Actor(ctx), strings.TrimSpace(in.Body.Text), files)
			if err != nil {
				return nil, fail(err)
			}
			msg, done := sent.Message, sent.Done
			if !again {
				m := front.Msg{ID: msg.ID, Source: source, Text: text, At: msg.At, Said: msg.Text, ByOther: !own}
				for _, f := range files {
					m.Files = append(m.Files, front.FileOf(f))
				}
				go func() {
					defer close(done)
					// The turn outlives the request; the answer arrives as a delivery.
					turn, err := d.Live.Message(context.WithoutCancel(ctx), in.Operator, m)
					if err == nil {
						return
					}
					// Sent again, it is to be taken again, unless the turn
					// started a job all the same, or a stop cut it: the Front
					// then answers it after the restart. A turn cut for
					// silence is cancelled too, but says so to the operator,
					// which a stop does not.
					kept := live.Kept(err)
					if !kept && len(turn.Tasks) == 0 && (len(turn.Deliveries) > 0 || !errors.Is(err, context.Canceled)) {
						g.Forget(in.Operator, in.Body.Key, msg.ID)
					}
					// The error is for the log: a failed turn's delivery says it
					// to the operator.
					d.Log.Warn("chat: the message's turn failed", "operator", in.Operator, "source", source, "err", err)
					switch {
					case slices.ContainsFunc(turn.Deliveries, func(a front.Delivery) bool { return a.Re == msg.ID }):
					case kept:
						g.Problem(in.Operator, msg.ID, restartingLine)
					default:
						const line = "That did not reach the assistant."
						g.Problem(in.Operator, msg.ID, line)
						now := time.Now()
						d.Live.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: in.Operator, Source: source,
							Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "web"}, Type: front.ItemUntaken, Data: front.UntakenData(m, line)})
					}
				}()
			}
			out := ChatSent{Message: msg}
			if !in.Body.Wait {
				return &body[ChatSent]{out}, nil
			}
			select {
			case <-done:
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(chatWait):
				return nil, fail(apperr.New(apperr.CodeDeadlineExceeded, "no answer within %s; it will arrive on the stream", chatWait))
			}
			later, _ := g.Messages(in.Operator, msg.Seq)
			for _, m := range later {
				if m.From == webchat.FromSystem && m.Re == msg.ID && m.Text == restartingLine {
					return nil, fail(apperr.New(apperr.CodeUnavailable, "wisp is restarting and will answer this message when it is back: don't send it again"))
				}
				if m.Re == msg.ID {
					out.Replies = append(out.Replies, m)
				}
			}
			return &body[ChatSent]{out}, nil
		})
}

// chatStream serves an operator's web chat (or with source=api, its API
// channel) as server-sent events: "message" events (a ChatMessage, id its
// sequence number) after the after query or Last-Event-ID.
func (d *Deps) chatStream(w http.ResponseWriter, r *http.Request) {
	g, err := d.chat(r.URL.Query().Get("source"))
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	operator := r.PathValue("operator")
	var after int64
	pos := r.URL.Query().Get("after")
	if pos == "" {
		pos = sse.LastEventID(r)
	}
	if pos != "" {
		if after, err = strconv.ParseInt(pos, 10, 64); err != nil || after < 0 {
			writeProblem(w, r, apperr.New(apperr.CodeInvalid, "after: a sequence number"))
			return
		}
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	sw, err := sse.NewWriter(w)
	if err != nil {
		return
	}
	hb := time.NewTicker(20 * time.Second)
	defer hb.Stop()
	for {
		msgs, more := g.Messages(operator, after)
		for _, m := range msgs {
			if err := sw.Event("message", strconv.FormatInt(m.Seq, 10), m); err != nil {
				return
			}
			after = m.Seq
		}
		select {
		case <-r.Context().Done():
			return
		case <-more:
		case <-hb.C:
			if err := sw.Comment("heartbeat"); err != nil {
				return
			}
		}
	}
}
