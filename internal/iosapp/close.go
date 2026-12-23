package iosapp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Closing the gaps a stop left (docs/ios-app.md, "After a restart"): the items
// of an answer are written before anything comes of it, so what is missing of
// it is found there.

// answer is a front.block that answers a message of the app.
type answer struct {
	turn, thread string
	Kind         string `json:"kind"`
	Target       string `json:"target"`
	Re           string `json:"re"`
	Text         string `json:"text"`
	N            int    `json:"n"`
	Spoken       bool   `json:"spoken"`
	New          bool   `json:"new"`
	// Files are as the item names them: the store has the rest of them.
	Files []attachment.Attachment `json:"files"`
}

// toApp says whether a is a delivery to the app, also once the setup has lost
// the app's own sources.
func (o *dispatcher) toApp(ctx context.Context, a answer) (bool, error) {
	switch {
	case a.Kind == front.KindNone || a.Kind == front.KindTask:
		return false, nil
	case a.Target == front.SourceApp || a.Target == front.SourceAppVoice:
		return true, nil
	}
	return setup.IsApp(ctx, o.g.cfg.DB.Read(), a.Target)
}

func (a answer) delivery() delivery {
	return delivery{front.Delivery{Kind: a.Kind, Target: a.Target, Re: a.Re, Text: a.Text, N: a.N, Spoken: a.Spoken, Files: a.Files}, a.turn}
}

// answersQuery takes the items first, which the id bounds. The playground's
// items share the operator's trace. An empty ref takes every message's. The rows
// of a group share a ref: each item still comes once.
const answersQuery = `SELECT i.span, i.thread, i.data FROM items i
	CROSS JOIN app_messages m ON m.operator = i.trace AND m.ref = json_extract(i.data, '$.re') AND m.ref <> ''
	LEFT JOIN conversations c ON c.id = i.conversation
	WHERE i.type = 'front.block' AND i.id >= ?1 AND +i.trace = ?2 AND (?3 = '' OR m.ref = ?3) AND COALESCE(c.playground, 0) = 0
	GROUP BY i.id ORDER BY i.id`

// answers are the blocks that answer the message ref, or every message of the
// app, as far back as a start looks.
func (o *dispatcher) answers(ctx context.Context, ref string) ([]answer, error) {
	window := giveUpAfter
	d, err := setup.FromResources(ctx, o.g.cfg.DB.Read())
	if err != nil {
		return nil, err
	}
	// An older row was removed on purpose.
	if keep := d.Conversations.Keep; keep > 0 {
		window = min(window, keep)
	}
	return o.answersFrom(ctx, ref, trace.NewID(time.Now().Add(-window)))
}

// answersFrom is answers from the item id from on; "" is all there are.
func (o *dispatcher) answersFrom(ctx context.Context, ref, from string) ([]answer, error) {
	o.g.cfg.Flush()
	rows, err := o.g.cfg.DB.Read().QueryContext(ctx, answersQuery, from, o.operator, ref)
	if err != nil {
		return nil, fmt.Errorf("iosapp: %w", err)
	}
	defer rows.Close()
	var out []answer
	for rows.Next() {
		var a answer
		var data string
		if err := rows.Scan(&a.turn, &a.thread, &data); err != nil {
			return nil, fmt.Errorf("iosapp: %w", err)
		}
		if err := json.Unmarshal([]byte(data), &a); err != nil {
			return nil, fmt.Errorf("iosapp: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// closeDeliveries stores the deliveries of the last day that have no rows.
func (o *dispatcher) closeDeliveries(ctx context.Context) error {
	as, err := o.answers(ctx, "")
	if err != nil {
		return err
	}
	return o.storeAll(ctx, as)
}

// storeAll stores those of the answers that go to the app and have no rows.
func (o *dispatcher) storeAll(ctx context.Context, as []answer) error {
	for _, a := range as {
		app, err := o.toApp(ctx, a)
		if err != nil {
			return err
		}
		if !app {
			continue
		}
		if err := o.store(ctx, a.delivery(), true); err != nil {
			return err
		}
	}
	return nil
}

// closeTasks gives the brain the tasks for ref, or for every message of the
// last day, that it doesn't have: with the operator's own words and time.
func (o *dispatcher) closeTasks(ctx context.Context, ref string) error {
	as, err := o.answers(ctx, ref)
	if err != nil {
		return err
	}
	for _, a := range as {
		if a.Kind != front.KindTask {
			continue
		}
		rows, err := o.g.cfg.App.AllByRef(ctx, o.operator, a.Re)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return applog.ErrNoRow
		}
		m, err := o.message(ctx, rows)
		if err != nil {
			return err
		}
		if err := o.a.GiveTask(ctx, o.operator, front.Task{Re: a.Re, Thread: a.thread, New: a.New, Text: a.Text,
			Said: m.Text, At: m.At, ReplyTo: m.ReplyTo}); err != nil {
			return err
		}
	}
	return nil
}
