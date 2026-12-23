package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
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

// lookAfter is how long after a release the gateway in use looks again: the
// message's item is written in the background.
const lookAfter = time.Second

// claim is a message a gateway has taken on. Message ids belong to wisp's own
// account.
type claim struct {
	account           int64
	operator, message string
}

// claims are the messages a process has taken on, so that none is handled
// twice.
type claims struct {
	mu sync.Mutex
	m  map[claim]bool
	// notes are the brain's notes the latest sent messages carried, by the
	// message, so that a reply to one is known for what it answers; noted
	// keeps their order. For a message that is not here, as after a restart,
	// the items are asked (Assistants.SentNote).
	notes map[claim]string
	noted []claim
	// missed are the senders of messages let go before their account was
	// found.
	missed map[int64]bool
	// calls is each operator's newest live call, of whichever gateway.
	calls map[string]*call
	// by is the gateway in use, and look reads what is waiting for it.
	by   *Gateway
	look func()
}

// take claims a message; false when it is claimed already.
func (c *claims) take(k claim) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m[k] {
		return false
	}
	if c.m == nil {
		c.m = map[claim]bool{}
	}
	c.m[k] = true
	return true
}

func (c *claims) has(k claim) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[k]
}

// maxNotes bounds the sent messages whose note is remembered.
const maxNotes = 1000

// carried remembers that the sent message k carried a note.
func (c *claims) carried(k claim, note string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.notes == nil {
		c.notes = map[claim]string{}
	}
	if _, ok := c.notes[k]; !ok {
		if len(c.noted) >= maxNotes {
			delete(c.notes, c.noted[0])
			c.noted = c.noted[1:]
		}
		c.noted = append(c.noted, k)
	}
	c.notes[k] = note
}

// note is the note the sent message k carried; empty when none is known.
func (c *claims) note(k claim) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.notes[k]
}

// maxMissed bounds the senders remembered.
const maxMissed = 1000

// miss remembers that a message of user was let go.
func (c *claims) miss(user int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.missed) >= maxMissed && !c.missed[user] {
		return
	}
	if c.missed == nil {
		c.missed = map[int64]bool{}
	}
	c.missed[user] = true
}

// missedBy says whether a message of user was let go, and forgets it.
func (c *claims) missedBy(user int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ok := c.missed[user]
	delete(c.missed, user)
	return ok
}

// forget drops the senders remembered.
func (c *claims) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.missed = nil
}

// callOn remembers x as the operator's newest live call.
func (c *claims) callOn(operator string, x *call) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls == nil {
		c.calls = map[string]*call{}
	}
	c.calls[operator] = x
}

// callOff says whether x's end is the end of the operator's call: not when a
// newer call has gone live meanwhile, as at a gateway that replaced x's, whose
// inbox is behind.
func (c *claims) callOff(operator string, x *call) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if latest := c.calls[operator]; latest != nil && latest != x {
		return false
	}
	delete(c.calls, operator)
	return true
}

// watch makes g the gateway in use.
func (c *claims) watch(g *Gateway, look func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.by, c.look = g, look
}

// release gives up messages g could not handle. The gateway in use looks
// again, unless that is g itself: what it can't take now it would be refused
// again at once, so that waits for its next look.
func (c *claims) release(g *Gateway, ks ...claim) {
	c.mu.Lock()
	for _, k := range ks {
		delete(c.m, k)
	}
	c.mu.Unlock()
	time.AfterFunc(lookAfter, func() {
		c.mu.Lock()
		by, look := c.by, c.look
		c.mu.Unlock()
		if look != nil && by != g {
			look()
		}
	})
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
func (g *Gateway) take(k claim, user int64, source, kind string, f func() bool) {
	g.emit(k.operator, "", source, itemInbox, map[string]any{"message": k.message, "account": k.account, "kind": kind, "user": user})
	queued := g.inbox(k.operator, func() {
		if f() {
			g.done(k)
		} else {
			g.cfg.claims.release(g, k) // the next look's, or the next gateway's
		}
	})
	if !queued {
		g.cfg.claims.release(g, k)
	}
}

func (g *Gateway) done(k claim) {
	g.emit(k.operator, "", SourceChat, itemInbox, map[string]any{"message": k.message, "account": k.account, "done": true})
}

// kept is the file of a message read again and its line, when it was saved
// before the stop.
func (g *Gateway) kept(op persona.Operator, again *front.Waiting) (attachment.Attachment, string, bool) {
	if again == nil || again.Attachment == "" {
		return attachment.Attachment{}, "", false
	}
	a, err := g.cfg.Attachments.Get(op.ID, again.Attachment)
	if err != nil {
		return attachment.Attachment{}, "", false
	}
	return a, a.Line(), true
}

// recoverAll reads every operator's waiting messages again, the operators
// beside each other, and returns once each is in its inbox.
func (g *Gateway) recoverAll(ctx context.Context) {
	var wg sync.WaitGroup
	g.mu.Lock()
	for user, o := range g.byUser {
		wg.Go(func() { g.recover(ctx, o, user) })
	}
	g.mu.Unlock()
	wg.Wait()
}

// recover reads the operator's waiting messages again and takes them in. One
// that is too old, or can't be read, is asked for again, once.
func (g *Gateway) recover(ctx context.Context, op persona.Operator, user int64) {
	account := g.cfg.Client.Account()
	if account == 0 {
		g.cfg.Log.Warn("telegram: own account unknown; what is waiting is left", "operator", op.ID)
		return
	}
	waiting, err := g.cfg.Assistants.Waiting(ctx, op.ID)
	if err != nil {
		g.cfg.Log.Warn("telegram: read what is waiting", "operator", op.ID, "err", err)
		return
	}
	// lost are claimed to be asked for again. However this look ends without
	// queueing that, they are another's to ask for.
	var lost []claim
	queued := false
	defer func() {
		if !queued && len(lost) > 0 {
			g.cfg.claims.release(g, lost...)
		}
	}()
	drop := func(k claim, why string) {
		if g.cfg.claims.take(k) {
			g.cfg.Log.Warn("telegram: a waiting message is dropped", "operator", op.ID, "message", k.message, "why", why)
			g.done(k)
		}
	}
	ask := func(k claim) {
		if g.cfg.claims.take(k) {
			lost = append(lost, k)
		}
	}
	for _, w := range waiting {
		if g.stopping() {
			return
		}
		k := claim{w.Account, op.ID, w.Message}
		switch {
		case g.cfg.claims.has(k):
		case w.Expired:
			drop(k, "older than a day")
		case w.Account != 0 && w.Account != account:
			drop(k, "it reached another account of wisp's")
		case w.User != user:
			drop(k, "the operator's account has changed")
		case w.Stale, w.Account == 0:
			// Without its account the id could name another message.
			ask(k)
		default:
			raw, err := g.read(ctx, user, w.Message)
			var refused *td.Error
			switch {
			case err == nil:
				if g.message(ctx, raw, &w) {
					lost = append(lost, k)
				}
			case g.stopping():
				return
			case errors.As(err, &refused) && refused.Code == 404:
				drop(k, "it was deleted")
			default:
				g.cfg.Log.Warn("telegram: read a waiting message", "operator", op.ID, "message", w.Message, "err", err)
				ask(k)
			}
		}
	}
	if len(lost) == 0 {
		return
	}
	queued = g.inbox(op.ID, func() {
		err := g.send(ctx, op, SourceChat, "", "", "I restarted before I could take in some of what you sent. Please send it again.", fate{})
		if err != nil {
			g.problem(op.ID, SourceChat, "send", err) // asked at the next start
			if g.stopping() {
				g.cfg.claims.release(g, lost...)
			}
			return
		}
		for _, k := range lost {
			g.done(k)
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
