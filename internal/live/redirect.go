package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

// What a channel can't carry goes to the web chat (docs/gateways.md, "When a
// channel has no gateway").

// itemRedirect is the item of a delivery shown in the web chat instead. It is
// what brings the message back to the web chat after a restart.
const itemRedirect = "gateway.redirect"

// restoreLimit bounds the redirected messages read back at a start.
const restoreLimit = 2000

var errNoAccount = errors.New("the channel has no account to call from")

// Fallback is the gateway of a channel that may have nothing to carry a
// delivery: it goes through the channel's own gateway when that can reach the
// operator, and to the web chat at once otherwise.
type Fallback struct {
	// Of is the channel ("telegram").
	Of string
	// Account returns the channel's gateway when it can reach the operator;
	// nil when the channel never has one.
	Account func(operator string) (Gateway, bool)
	// Pending says the channel's gateway is still connecting, so that what a
	// restart cut waits for it; nil: never.
	Pending func() bool
	// Calls are the sources that are calls: they are not redirected, their
	// failure leaves the text to the source's companion.
	Calls []string
	Web   *webchat.Gateway
	// Record keeps the item of a redirected delivery (Manager.Emit).
	Record func(trace.Item)
}

// Channel is the channel it stands in for.
func (f *Fallback) Channel() string { return f.Of }

// Connecting says the channel's own gateway may be there shortly.
func (f *Fallback) Connecting() bool { return f.Pending != nil && f.Pending() }

func (f *Fallback) account(operator string) (Gateway, bool) {
	if f.Account == nil {
		return nil, false
	}
	return f.Account(operator)
}

// Deliver sends d on the channel, or shows it in the web chat.
func (f *Fallback) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	if g, ok := f.account(op.ID); ok {
		return g.Deliver(ctx, op, d, turn)
	}
	if slices.Contains(f.Calls, d.Target) {
		return fmt.Errorf("%w (%s)", errNoAccount, f.Of)
	}
	now := time.Now()
	r := redirected{ID: trace.NewID(now), Channel: f.Of, Target: d.Target, Kind: d.Kind, Re: d.Re, Text: d.Text, Files: d.Files}
	f.Record(trace.Item{ID: r.ID, TS: now, Trace: op.ID, Span: turn, Source: d.Target,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "live"}, Type: itemRedirect, Data: r})
	r.show(f.Web, op.ID, now)
	return nil
}

// Hangup ends a call on the channel's own gateway.
func (f *Fallback) Hangup(ctx context.Context, op persona.Operator, source, turn string) error {
	g, ok := f.account(op.ID)
	h, can := g.(HangingUp)
	if !ok || !can {
		return fmt.Errorf("the %s gateway can't hang up", f.Of)
	}
	return h.Hangup(ctx, op, source, turn)
}

// redirected is the data of an itemRedirect item.
type redirected struct {
	ID      string                  `json:"id"`
	Channel string                  `json:"channel"`
	Target  string                  `json:"target"`
	Kind    string                  `json:"kind"`
	Re      string                  `json:"re,omitempty"`
	Text    string                  `json:"text"`
	Files   []attachment.Attachment `json:"files,omitempty"`
}

func (r redirected) show(web *webchat.Gateway, operator string, at time.Time) {
	web.Redirected(operator, webchat.Message{ID: r.ID, Text: r.Text, Kind: r.Kind, Re: r.Re, Source: webchat.Source,
		For: r.Channel, Files: r.Files}, at)
}

// Restore puts the redirected messages back into the web chat, whose log
// does not outlive wisp. Call it once, before anything is delivered.
func Restore(ctx context.Context, db *store.DB, web *webchat.Gateway) error {
	rows, err := db.Read().QueryContext(ctx, `SELECT trace, ts, data FROM
		(SELECT id, trace, ts, data FROM items WHERE type = ? ORDER BY id DESC LIMIT ?) ORDER BY id`, itemRedirect, restoreLimit)
	if err != nil {
		return fmt.Errorf("live: restore the web chat: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var operator, data string
		var ts int64
		if err := rows.Scan(&operator, &ts, &data); err != nil {
			return fmt.Errorf("live: restore the web chat: %w", err)
		}
		var r redirected
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return fmt.Errorf("live: restore the web chat: %w", err)
		}
		r.show(web, operator, time.UnixMilli(ts))
	}
	return rows.Err()
}
