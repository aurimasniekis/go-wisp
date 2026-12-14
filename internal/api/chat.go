package api

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sse"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

var errNoChat = apperr.New(apperr.CodeUnavailable, "web chat is off on this server")

// ChatMessage is a line of the web chat.
type ChatMessage = webchat.Message

// chatOperator checks the chat runs and the operator has a live assistant,
// starting the live assistants on first use.
func (d *Deps) chatOperator(operator string) error {
	if d.Chat == nil || d.Live == nil {
		return errNoChat
	}
	if err := d.Live.Ensure(); err != nil {
		d.Log.Warn("live: start", "err", err)
	}
	if !slices.ContainsFunc(d.Live.Operators(), func(o persona.Operator) bool { return o.ID == operator }) {
		return apperr.New(apperr.CodeNotFound, "operator %q has no live assistant", operator)
	}
	return nil
}

func registerChat(a huma.API, d *Deps) {
	tag := "Chat"
	type listIn struct {
		Operator string `path:"operator"`
		After    int64  `query:"after" minimum:"0" doc:"Only messages after this sequence number"`
	}
	huma.Register(a, op("list-chat", http.MethodGet, "/chat/{operator}/messages", "The web chat with an operator's live assistant (what this server keeps)", tag),
		func(_ context.Context, in *listIn) (*body[list[ChatMessage]], error) {
			if d.Chat == nil {
				return nil, fail(errNoChat)
			}
			msgs, _ := d.Chat.Messages(in.Operator, in.After)
			if msgs == nil {
				msgs = []ChatMessage{}
			}
			return &body[list[ChatMessage]]{list[ChatMessage]{Items: msgs}}, nil
		})
	type sayIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Text string `json:"text" minLength:"1" maxLength:"8000"`
		}
	}
	huma.Register(a, op("send-chat", http.MethodPost, "/chat/{operator}/messages",
		"Write to an operator's live assistant on web_chat; its answers arrive on the stream", tag),
		func(ctx context.Context, in *sayIn) (*body[ChatMessage], error) {
			text := strings.TrimSpace(in.Body.Text)
			if text == "" {
				return nil, fail(apperr.New(apperr.CodeInvalid, "empty message"))
			}
			if err := d.chatOperator(in.Operator); err != nil {
				return nil, fail(err)
			}
			msg := d.Chat.Said(in.Operator, Actor(ctx), text)
			go func() {
				// The turn outlives the request; the answer arrives as a delivery.
				_, err := d.Live.Message(context.WithoutCancel(ctx), in.Operator, front.Msg{ID: msg.ID, Source: webchat.Source, Text: text})
				if err != nil {
					d.Chat.Problem(in.Operator, msg.ID, "That did not reach the assistant: "+err.Error())
				}
			}()
			return &body[ChatMessage]{msg}, nil
		})
}

// chatStream serves an operator's web chat as server-sent events:
// "message" events (a ChatMessage, id its sequence number) after the
// after query or Last-Event-ID.
func (d *Deps) chatStream(w http.ResponseWriter, r *http.Request) {
	if d.Chat == nil {
		writeProblem(w, r, errNoChat)
		return
	}
	operator := r.PathValue("operator")
	var after int64
	pos := r.URL.Query().Get("after")
	if pos == "" {
		pos = sse.LastEventID(r)
	}
	if pos != "" {
		var err error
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
		msgs, more := d.Chat.Messages(operator, after)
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
