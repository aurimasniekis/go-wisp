package telegram

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// Before the first Resolve has finished, nobody can tell an operator's message
// or call from a stranger's: they are held, in memory only, in the order they
// came (docs/gateways.md, "Before the accounts are found").

// Limits of what is held (variables for the tests).
var (
	holdFor = 2 * time.Minute
	maxHeld = 1000
)

// maxHeldSender is what is held of one sender, under maxHeld: a stranger can't
// use it all up, and an operator's share fits their inbox.
const maxHeldSender = 50

// What the operator is told of a message that was let go before their account
// was found.
const missedLine = "I couldn't take in something you sent a little while ago. Please send it again."

// gated takes an update that depends on who sent it: at once, or after what
// is held.
func (g *Gateway) gated(ctx context.Context, u td.Update) {
	user, ok := from(u)
	if !ok {
		return // never taken, so never held
	}
	g.gate.Lock()
	defer g.gate.Unlock()
	switch {
	case !g.holding, g.known && u.Type == "updateCall":
	case len(g.held) >= maxHeld || g.heldBy[user] >= maxHeldSender:
		if !g.overflowed {
			g.overflowed = true
			g.cfg.Log.Warn("telegram: too much came before the operators' accounts were found; the rest is let go", "held", len(g.held))
		}
	default:
		g.held = append(g.held, u)
		if g.heldBy == nil {
			g.heldBy = map[int64]int{}
		}
		g.heldBy[user]++
		if g.expiry == nil {
			g.expiry = time.AfterFunc(holdFor, func() {
				g.gate.Lock()
				defer g.gate.Unlock()
				if g.holding && !g.known {
					g.cfg.Log.Warn("telegram: the operators' accounts were not found in time", "held", len(g.held))
					g.unhold(context.Background(), true)
				}
			})
		}
		return
	}
	g.dispatch(ctx, u)
}

// from is whose message or call an update is; false for a message the gateway
// takes from nobody.
func from(u td.Update) (int64, bool) {
	if u.Type == "updateCall" {
		c, ok := td.CallOf(u)
		return c.UserID, ok
	}
	var in incoming
	if json.Unmarshal(u.Raw, &in) != nil || !in.private() {
		return 0, false
	}
	return int64(in.Message.Sender.UserID), true
}

// unhold takes what is held, in order, and holds nothing from now on; calls
// false leaves the held calls, as the gateway is closing. The caller holds
// gate.
func (g *Gateway) unhold(ctx context.Context, calls bool) {
	g.holding = false
	if g.expiry != nil {
		g.expiry.Stop()
	}
	held := g.held
	g.held, g.heldBy = nil, nil
	for _, u := range held {
		if calls || u.Type != "updateCall" {
			g.dispatch(ctx, u)
		}
	}
}

// unholdCalls takes the held calls, which can't wait, and keeps the messages.
// The caller holds gate.
func (g *Gateway) unholdCalls(ctx context.Context) {
	held := g.held
	g.held = nil
	for _, u := range held {
		if u.Type == "updateCall" {
			g.dispatch(ctx, u)
		} else {
			g.held = append(g.held, u)
		}
	}
}

// itemMissed is the item of a message the operator was told was let go.
const itemMissed = "telegram.missed"

// tellMissed tells the operators whose messages were let go, now that their
// accounts are known: those of this run, and those a run that stopped recorded
// (telegram.ignored). What can't be sent is tried at the next Resolve.
func (g *Gateway) tellMissed(ctx context.Context) {
	g.mu.Lock()
	users, missed := map[int64]persona.Operator{}, map[int64]bool{}
	for user, o := range g.byUser {
		users[user], missed[user] = o, g.cfg.claims.missedBy(user)
	}
	if g.found {
		// The rest are strangers'.
		g.cfg.claims.forget()
	}
	g.mu.Unlock()
	for user, op := range users {
		now := missed[user]
		if !g.inbox(op.ID, func() {
			ids, err := g.cfg.Assistants.Missed(ctx, user)
			if err != nil {
				g.cfg.Log.Warn("telegram: read what was let go", "operator", op.ID, "err", err)
			}
			if !now && len(ids) == 0 {
				return
			}
			if !g.tell(ctx, op, missedLine) {
				if now {
					g.cfg.claims.miss(user)
				}
				return
			}
			for _, id := range ids {
				g.emit(op.ID, "", SourceChat, itemMissed, map[string]any{"user": user, "message": id})
			}
		}) && now {
			g.cfg.claims.miss(user)
		}
	}
}

// ignored records a message of somebody who is not known to be an operator:
// who and what kind, never what it says. While not every operator's account
// is found it may be an operator's, so its id is recorded and its sender
// remembered.
func (g *Gateway) ignored(user, message int64, kind string) {
	g.mu.Lock()
	allowed, found := g.allowed[user], g.found
	g.mu.Unlock()
	data := map[string]any{"user": user, "kind": kind}
	why := "not an operator"
	if !found {
		data["message"] = message
	}
	switch {
	case allowed:
		why = "allowed, but only operators are answered for now"
	case !found:
		why = "not known to be an operator: not every operator's account is found"
		g.cfg.claims.miss(user)
	}
	data["why"] = why
	g.emit("", "", SourceChat, "telegram.ignored", data)
}
