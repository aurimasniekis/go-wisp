package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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

// A start reads back each operator's redirected messages of the last
// restoreAge, up to restoreLimit of them (what the web chat keeps).
const (
	restoreAge   = 7 * 24 * time.Hour
	restoreLimit = 500
)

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
	// NotSent says that an error of the channel's gateway means nothing was
	// sent; nil: no error is known to.
	NotSent func(error) bool
	Web     *webchat.Gateway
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

// Deliver sends d on the channel, or shows it in the web chat. A send that
// fails as the account goes away is shown there too.
func (f *Fallback) Deliver(ctx context.Context, op persona.Operator, d front.Delivery, turn string) error {
	call := slices.Contains(f.Calls, d.Target)
	g, ok := f.account(op.ID)
	if !ok {
		if call {
			return fmt.Errorf("%w (%s)", errNoAccount, f.Of)
		}
		f.redirect(op.ID, d, turn, d.Text, nil)
		return nil
	}
	err := g.Deliver(ctx, op, d, turn)
	if err == nil || call {
		return err
	}
	if _, ok := f.account(op.ID); ok {
		return err
	}
	text := d.Text
	if f.NotSent == nil || !f.NotSent(err) {
		text = strings.TrimSpace(text + "\n\n(This may also have arrived on " + strings.ToUpper(f.Of[:1]) + f.Of[1:] + ".)")
	}
	f.redirect(op.ID, d, turn, text, err)
	return nil
}

// redirect shows d in the web chat as text, and records it; failed is the
// error of the send that was tried first.
func (f *Fallback) redirect(operator string, d front.Delivery, turn, text string, failed error) {
	now := time.Now()
	r := redirected{ID: trace.NewID(now), Channel: f.Of, Target: d.Target, Kind: d.Kind, Re: d.Re, Text: text, Files: d.Files}
	if failed != nil {
		r.Error = failed.Error()
	}
	f.Record(trace.Item{ID: r.ID, TS: now, Trace: operator, Span: turn, Source: d.Target,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "live"}, Type: itemRedirect, Data: r})
	r.show(f.Web, operator, now)
	d.Arrived(webchat.Source)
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
	// Error is why the send on the channel failed, when one was tried.
	Error string `json:"error,omitempty"`
}

func (r redirected) show(web *webchat.Gateway, operator string, at time.Time) {
	web.Redirected(operator, webchat.Message{ID: r.ID, Text: r.Text, Kind: r.Kind, Re: r.Re, Source: webchat.Source,
		For: r.Channel, Files: r.Files}, at)
}

// Restore puts the recent redirected messages back into the web chat, whose
// log does not outlive wisp. A message that can't be read is left out with a
// warning. Call it once, before anything is delivered.
func Restore(ctx context.Context, db *store.DB, web *webchat.Gateway, log *slog.Logger) error {
	rows, err := db.Read().QueryContext(ctx, `SELECT id, trace, ts, data FROM
		(SELECT id, trace, ts, data, row_number() OVER (PARTITION BY trace ORDER BY id DESC) AS newest
			FROM items WHERE type = ? AND ts >= ?)
		WHERE newest <= ? ORDER BY id`, itemRedirect, time.Now().Add(-restoreAge).UnixMilli(), restoreLimit)
	if err != nil {
		return fmt.Errorf("live: restore the web chat: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, operator, data string
		var ts int64
		if err := rows.Scan(&id, &operator, &ts, &data); err != nil {
			return fmt.Errorf("live: restore the web chat: %w", err)
		}
		var r redirected
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			log.Warn("live: restore the web chat: a message is left out", "item", id, "operator", operator, "err", err)
			continue
		}
		if r.Text == "" && len(r.Files) == 0 {
			log.Warn("live: restore the web chat: a message is left out", "item", id, "operator", operator, "err", "it has no text and no files")
			continue
		}
		r.show(web, operator, time.UnixMilli(ts))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("live: restore the web chat: %w", err)
	}
	return nil
}
