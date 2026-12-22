package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// What a stop leaves waiting (docs/gateways.md, "Over a restart"). Every
// received message is recorded as waiting before anything is done with it,
// and as done once the assistants took it or the operator was told why not.
// What is still waiting at the next start is read again from Telegram, so
// nothing of it is kept here.

// itemInbox is the item of a waiting message, and of its end.
const itemInbox = "gateway.inbox"

// claims are the messages a process has taken on, so that none is handled
// twice.
type claims struct {
	mu sync.Mutex
	m  map[string]bool
}

// take claims a message; false when it is claimed already.
func (c *claims) take(operator, id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m[operator+"/"+id] {
		return false
	}
	if c.m == nil {
		c.m = map[string]bool{}
	}
	c.m[operator+"/"+id] = true
	return true
}

func (c *claims) has(operator, id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[operator+"/"+id]
}

func (c *claims) release(operator, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, operator+"/"+id)
}

// stopping says the gateway takes no more input: what fails now may be
// failing only for that.
func (g *Gateway) stopping() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

// take records a claimed message as waiting and puts f, which handles it,
// into the operator's inbox. f says whether it is done with.
func (g *Gateway) take(op persona.Operator, user int64, id, source, kind string, f func() bool) {
	g.emit(op.ID, "", source, itemInbox, map[string]any{"message": id, "kind": kind, "user": user})
	g.inbox(op.ID, func() {
		switch {
		case f():
			g.done(op.ID, id)
		case g.stopping():
			g.cfg.claims.release(op.ID, id) // the next gateway's
		}
	})
}

func (g *Gateway) done(operator, id string) {
	g.emit(operator, "", SourceChat, itemInbox, map[string]any{"message": id, "done": true})
}

// kept is the line of the file of a message read again, when it was saved
// before the stop.
func (g *Gateway) kept(op persona.Operator, again *front.Waiting) (string, bool) {
	if again == nil || again.Attachment == "" {
		return "", false
	}
	a, err := g.cfg.Attachments.Get(op.ID, again.Attachment)
	if err != nil {
		return "", false
	}
	return a.Line(), true
}

// recover reads the operator's waiting messages again and takes them in. One
// that is too old, or can't be read, is asked for again, once.
func (g *Gateway) recover(ctx context.Context, op persona.Operator, user int64) {
	waiting, err := g.cfg.Assistants.Waiting(ctx, op.ID)
	if err != nil {
		g.cfg.Log.Warn("telegram: read what is waiting", "operator", op.ID, "err", err)
		return
	}
	var lost []string
	drop := func(w front.Waiting, why string) {
		if g.cfg.claims.take(op.ID, w.Message) {
			g.cfg.Log.Warn("telegram: a waiting message is dropped", "operator", op.ID, "message", w.Message, "why", why)
			g.done(op.ID, w.Message)
		}
	}
	for _, w := range waiting {
		if g.stopping() {
			return
		}
		switch {
		case g.cfg.claims.has(op.ID, w.Message):
		case w.Expired:
			drop(w, "older than a day")
		case w.User != user:
			drop(w, "the operator's account has changed")
		case w.Stale:
			if g.cfg.claims.take(op.ID, w.Message) {
				lost = append(lost, w.Message)
			}
		default:
			raw, err := g.read(ctx, user, w.Message)
			var refused *td.Error
			switch {
			case err == nil:
				g.message(ctx, raw, &w)
			case g.stopping():
				return
			case errors.As(err, &refused) && refused.Code == 404:
				drop(w, "it was deleted")
			default:
				g.cfg.Log.Warn("telegram: read a waiting message", "operator", op.ID, "message", w.Message, "err", err)
				if g.cfg.claims.take(op.ID, w.Message) {
					lost = append(lost, w.Message)
				}
			}
		}
	}
	if len(lost) == 0 {
		return
	}
	g.inbox(op.ID, func() {
		err := g.send(ctx, op, SourceChat, "", "I restarted before I could take in some of what you sent. Please send it again.")
		if err != nil {
			g.problem(op.ID, SourceChat, "send", err) // asked at the next start
			return
		}
		for _, id := range lost {
			g.done(op.ID, id)
		}
	})
}

// read reads a message again, as the update that brought it held it.
func (g *Gateway) read(ctx context.Context, user int64, id string) (json.RawMessage, error) {
	n, err := strconv.ParseInt(strings.TrimPrefix(id, "tg-"), 10, 64)
	if err != nil {
		return nil, err
	}
	m, err := g.cfg.Client.Message(ctx, user, n)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]json.RawMessage{"message": m})
}
