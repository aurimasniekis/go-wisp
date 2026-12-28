package iosapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// answer is a front.block that answers a message of the app or a note, or the
// runtime.guard item of a note's files that no block took along.
type answer struct {
	turn, thread string
	message      bool   // it answers a message of the app
	Kind         string `json:"kind"`
	Target       string `json:"target"`
	Re           string `json:"re"`
	Text         string `json:"text"`
	N            int    `json:"n"`
	Spoken       bool   `json:"spoken"`
	New          bool   `json:"new"`
	Waiting      bool   `json:"waiting"` // says that a job waits for a turn
	Job          string `json:"job"`     // the note's, when it has a home
	// Written by versions up to 0.2.0, which asked a question outside the app
	// too: Asked is on the app's delivery of it, Copy on the other.
	Asked bool `json:"asked"`
	Copy  bool `json:"copy"`
	// Files are as the item names them: the store has the rest of them.
	Files []attachment.Attachment `json:"files"`
	After struct {
		Kind   string `json:"kind"`
		Target string `json:"target"`
	} `json:"after"`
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
	return delivery{Delivery: front.Delivery{Kind: a.Kind, Target: a.Target, Re: a.Re, Note: !a.message, Text: a.Text, N: a.N, Spoken: a.Spoken,
		Job: a.Job, Files: a.Files}, turn: a.turn, askedOut: a.Asked}
}

// answersQuery takes the items first, which the id bounds. A message of another
// channel is none of the app's. The playground's
// items share the operator's trace. An empty ref takes every message's and
// note's. A guard's item is a delivery only when it has a number. The rows of a
// group share a ref: each item still comes once.
const answersQuery = `SELECT i.span, i.thread, i.data, m.id IS NOT NULL FROM items i
	LEFT JOIN app_messages m ON m.operator = i.trace AND m.ref = json_extract(i.data, '$.re') AND m.ref <> '' AND m.kind = 'message' AND m.via = ''
	LEFT JOIN conversations c ON c.id = i.conversation
	WHERE (i.type = 'front.block' OR i.type = 'runtime.guard' AND json_extract(i.data, '$.n') IS NOT NULL)
	AND i.id >= ?1 AND +i.trace = ?2 AND (?3 = '' OR m.ref = ?3) AND COALESCE(c.playground, 0) = 0
	GROUP BY i.id ORDER BY i.id`

// answers are the blocks that answer the message ref, or everything the Front
// answered, as far back as a start looks.
func (o *dispatcher) answers(ctx context.Context, ref string) ([]answer, error) {
	from, err := o.lookFrom(ctx)
	if err != nil {
		return nil, err
	}
	return o.answersFrom(ctx, ref, from)
}

// lookFrom is the item id from which on a start looks back.
func (o *dispatcher) lookFrom(ctx context.Context) (string, error) {
	window := giveUpAfter
	d, err := setup.FromResources(ctx, o.g.cfg.DB.Read())
	if err != nil {
		return "", err
	}
	// An older row was removed on purpose.
	if keep := d.Conversations.Keep; keep > 0 {
		window = min(window, keep)
	}
	return trace.NewID(time.Now().Add(-window)), nil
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
		if err := rows.Scan(&a.turn, &a.thread, &data, &a.message); err != nil {
			return nil, fmt.Errorf("iosapp: %w", err)
		}
		if err := json.Unmarshal([]byte(data), &a); err != nil {
			return nil, fmt.Errorf("iosapp: %w", err)
		}
		if a.Kind == "" { // a guard's
			a.Kind, a.Target = a.After.Kind, a.After.Target
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// closeDeliveries stores the deliveries of the last day that have no rows. The
// word that a job waited is stale by now, as the line is made anew: it gets none.
func (o *dispatcher) closeDeliveries(ctx context.Context) error {
	as, err := o.answers(ctx, "")
	if err != nil {
		return err
	}
	return o.storeAll(ctx, slices.DeleteFunc(as, func(a answer) bool { return a.Waiting }))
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
		if err := o.storeLate(ctx, a.delivery()); err != nil {
			return err
		}
	}
	return nil
}

// closeTasks gives the brain the tasks for ref, or for every message and every
// note of a job with a home, in the items from the id from on, that it doesn't
// have: a message's
// with the operator's own words and time. A job that was promised runs: for one
// message conversations.keep doesn't matter (see answered).
func (o *dispatcher) closeTasks(ctx context.Context, ref, from string) error {
	as, err := o.answersFrom(ctx, ref, from)
	if err != nil {
		return err
	}
	for _, a := range as {
		if err := o.giveTask(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

// giveKept is closeTasks for a look that is tried again while the brain is
// away, every Config.Poll: what it found is kept, so that the items, up to a
// day of them, aren't read each time. When the brain has all of that, one more
// look finds what came up while it was away.
func (o *dispatcher) giveKept(ctx context.Context, ref, from string) error {
	for {
		again := o.kept != nil && o.keptFor == ref
		if !again {
			as, err := o.answersFrom(ctx, ref, from)
			if err != nil {
				return err
			}
			o.kept, o.keptFor = append([]answer{}, slices.DeleteFunc(as, func(a answer) bool { return !a.task() })...), ref
		}
		for len(o.kept) > 0 {
			// A task whose message was pruned has nothing to give: it is dropped, so the ones after it go on.
			if err := o.giveTask(ctx, o.kept[0]); err != nil && !errors.Is(err, applog.ErrNoRow) {
				return err
			}
			o.kept = o.kept[1:]
		}
		o.kept = nil
		if !again {
			return nil
		}
	}
}

// task says whether an answer is work the brain is to have.
func (a answer) task() bool { return a.Kind == front.KindTask && (a.message || a.Job != "") }

// giveTask gives the brain the task of an answer, if it is one and it doesn't
// have it.
func (o *dispatcher) giveTask(ctx context.Context, a answer) error {
	if !a.task() {
		return nil
	}
	t := front.Task{Re: a.Re, Thread: a.thread, New: a.New, Text: a.Text, Job: a.Job}
	if !a.message {
		return o.a.GiveTask(ctx, o.operator, t)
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
	t.Said, t.At, t.ReplyTo, t.Source, t.Chat = m.Text, m.At, m.ReplyTo, m.Source, m.Chat
	return o.a.GiveTask(ctx, o.operator, t)
}
