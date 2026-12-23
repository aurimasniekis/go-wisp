// Package webchat is the console's chat with an operator's live assistant
// (docs/gateways.md, "Web chat"), and the API channel's gateway, which works
// the same way. What the operator writes is a message on the channel's
// source; what the persona delivers on the channel is kept in a
// per-operator log that the page or client follows, by sequence number.
// With the log go the keys the operator's messages were sent under, so that
// one sent again is taken once. The log does not outlive wisp, but the pages that follow it do: its numbers
// start at the time, so that they go on rising over a restart, and a line is
// known by its ID.
package webchat

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// The sources the gateways write as, and their channels.
const (
	Source    = "web_chat"
	APISource = "api"
)

// keep is how many messages each operator's log keeps, and how many of the
// keys they were sent under.
const keep = 500

var errKeyReused = apperr.New(apperr.CodeConflict, "that key was used for another message")

// Who wrote a message.
const (
	FromOperator = "operator"
	FromPersona  = "persona"
	// FromSystem is the gateway saying something went wrong.
	FromSystem = "system"
)

// Message is one line of the chat.
type Message struct {
	Seq  int64     `json:"seq"`
	ID   string    `json:"id"`
	From string    `json:"from"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// By is the account that wrote an operator message.
	By string `json:"by,omitempty"`
	// Kind is a persona message's delivery kind: reply or send.
	Kind string `json:"kind,omitempty"`
	// Re is the message it answers.
	Re string `json:"re,omitempty"`
	// Source is the source a persona message was delivered on.
	Source string `json:"source,omitempty"`
	// For is the channel ("telegram") a message was meant for, when that had
	// nothing to carry it and it came here instead.
	For string `json:"for,omitempty"`
	// Files are the files it carries (GET /attachments/{operator}/{id}).
	Files []attachment.Attachment `json:"files,omitempty"`
	// Key is the key an operator message was sent under: a sender that lost
	// the answer sees by it that the message arrived.
	Key string `json:"key,omitempty"`
}

// Gateway is the web channel's gateway. It is safe for concurrent use.
type Gateway struct {
	channel string
	now     func() time.Time

	mu   sync.Mutex
	logs map[string]*chatLog
}

type chatLog struct {
	msgs []Message
	seq  int64         // the last number given out, or where they start
	more chan struct{} // closed when a message is added
	sent map[string]Sent
	keys []string // the keys of sent, oldest first
}

// Sent is a message of the operator's. Done is for the caller that added it
// to close once its turn is over, for those who sent it again to wait on.
type Sent struct {
	Message Message
	Done    chan struct{}
}

// New returns the gateway of a channel: "web" or "api".
func New(channel string) *Gateway {
	return &Gateway{channel: channel, now: time.Now, logs: map[string]*chatLog{}}
}

// Channel is the channel it serves.
func (g *Gateway) Channel() string { return g.channel }

// Deliver adds what the persona says on a web source to the operator's log.
func (g *Gateway) Deliver(_ context.Context, op persona.Operator, d front.Delivery, _ string) error {
	g.add(op.ID, Message{From: FromPersona, Text: d.Text, Kind: d.Kind, Re: d.Re, Source: d.Target, Files: d.Files})
	d.Arrived(d.Target)
	return nil
}

// Redirected adds a message meant for another channel, which was said at at.
func (g *Gateway) Redirected(operator string, m Message, at time.Time) {
	m.From, m.At = FromPersona, at.UTC()
	g.add(operator, m)
}

// Said adds the operator's own message (written by the account by, with
// the files it carries) and returns it; its ID is the Front message id.
func (g *Gateway) Said(operator, by, text string, files []attachment.Attachment) Message {
	return g.add(operator, Message{From: FromOperator, Text: text, By: by, Files: files})
}

// SaidOnce is Said for a message sent under a key ("": none). When the key is
// remembered for the operator, nothing is added: again is true and the first
// message is returned, or an error when text or files differ from its own.
func (g *Gateway) SaidOnce(operator, key, by, text string, files []attachment.Attachment) (s Sent, again bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.log(operator)
	if first, ok := l.sent[key]; ok {
		sameFile := func(a, b attachment.Attachment) bool { return a.ID == b.ID }
		if first.Message.Text != text || !slices.EqualFunc(first.Message.Files, files, sameFile) {
			return Sent{}, false, errKeyReused
		}
		return first, true, nil
	}
	key = strings.Clone(key)
	s = Sent{Message: g.append(l, Message{From: FromOperator, Text: text, By: by, Files: files, Key: key}), Done: make(chan struct{})}
	if key == "" {
		return s, false, nil
	}
	if len(l.keys) >= keep {
		delete(l.sent, l.keys[0])
		l.keys = l.keys[1:]
	}
	l.sent[key] = s
	l.keys = append(l.keys, key)
	return s, false, nil
}

// Forget drops the key of the message id, so that sending it again adds it
// again: for one that did not go through.
func (g *Gateway) Forget(operator, key, id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.log(operator)
	if l.sent[key].Message.ID != id {
		return // none, or a later message's by now
	}
	delete(l.sent, key)
	l.keys = slices.DeleteFunc(l.keys, func(k string) bool { return k == key })
}

// Problem adds a line saying a message did not go through.
func (g *Gateway) Problem(operator, re, text string) Message {
	return g.add(operator, Message{From: FromSystem, Text: text, Re: re})
}

func (g *Gateway) add(operator string, m Message) Message {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.append(g.log(operator), m)
}

// append adds a message to a log. g.mu is held.
func (g *Gateway) append(l *chatLog, m Message) Message {
	l.seq++
	m.Seq = l.seq
	if m.At.IsZero() {
		m.At = g.now().UTC()
	}
	if m.ID == "" {
		m.ID = trace.NewID(m.At)
	}
	l.msgs = append(l.msgs, m)
	if len(l.msgs) > keep {
		l.msgs = append([]Message(nil), l.msgs[len(l.msgs)-keep:]...)
	}
	close(l.more)
	l.more = make(chan struct{})
	return m
}

// log returns the operator's log. g.mu is held.
func (g *Gateway) log(operator string) *chatLog {
	l := g.logs[operator]
	if l == nil {
		// Unix milliseconds: exact as a JavaScript number.
		l = &chatLog{seq: g.now().UnixMilli(), more: make(chan struct{}), sent: map[string]Sent{}}
		g.logs[operator] = l
	}
	return l
}

// Messages returns the operator's messages after seq (0: all it keeps),
// and a channel closed when another arrives. A seq higher than any it has
// given is from before a restart with the clock set back: all it keeps.
func (g *Gateway) Messages(operator string, after int64) ([]Message, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.log(operator)
	if after > l.seq {
		after = 0
	}
	var out []Message
	for _, m := range l.msgs {
		if m.Seq > after {
			out = append(out, m)
		}
	}
	return out, l.more
}
