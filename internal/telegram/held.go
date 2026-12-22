package telegram

import (
	"context"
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

// What the operator is told of a message that was let go before their account
// was found.
const missedLine = "I couldn't take in something you sent a little while ago. Please send it again."

// gated takes an update that depends on who sent it: at once, or after what
// is held.
func (g *Gateway) gated(ctx context.Context, u td.Update) {
	g.gate.Lock()
	defer g.gate.Unlock()
	switch {
	case !g.holding:
	case len(g.held) >= maxHeld:
		if !g.overflowed {
			g.overflowed = true
			g.cfg.Log.Warn("telegram: too much came before the operators' accounts were found; the rest is let go", "held", len(g.held))
		}
	default:
		g.held = append(g.held, u)
		if g.expiry == nil {
			g.expiry = time.AfterFunc(holdFor, func() {
				g.gate.Lock()
				defer g.gate.Unlock()
				if g.holding {
					g.cfg.Log.Warn("telegram: the operators' accounts were not found in time", "held", len(g.held))
					g.unhold(context.Background(), true)
				}
			})
		}
		return
	}
	g.dispatch(ctx, u)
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
	g.held = nil
	for _, u := range held {
		if calls || u.Type != "updateCall" {
			g.dispatch(ctx, u)
		}
	}
}

// tellMissed tells the operators whose messages were let go, now that their
// accounts are known. What can't be sent is tried at the next Resolve.
func (g *Gateway) tellMissed(ctx context.Context) {
	g.mu.Lock()
	missed := map[int64]persona.Operator{}
	for user, o := range g.byUser {
		if g.cfg.claims.missedBy(user) {
			missed[user] = o
		}
	}
	g.mu.Unlock()
	for user, op := range missed {
		if !g.inbox(op.ID, func() {
			if !g.tell(ctx, op, missedLine) {
				g.cfg.claims.miss(user)
			}
		}) {
			g.cfg.claims.miss(user)
		}
	}
}

// ignored records a message of somebody who is not known to be an operator:
// who and what kind, never what it says. While not every operator's account
// is found it may be an operator's, so its sender is remembered.
func (g *Gateway) ignored(user, message int64, kind string) {
	g.mu.Lock()
	allowed, found := g.allowed[user], g.found
	g.mu.Unlock()
	why := "not an operator"
	switch {
	case allowed:
		why = "allowed, but only operators are answered for now"
	case !found:
		why = "not known to be an operator: not every operator's account is found"
		g.cfg.claims.miss(user)
	}
	g.emit("", "", SourceChat, "telegram.ignored", map[string]any{"user": user, "message": message, "kind": kind, "why": why})
}
