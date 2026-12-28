package iosapp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/talksort"
)

// Sorting and naming talks (docs/ios-app.md, "Sorting and naming a talk"). It
// runs in the talk watcher's goroutine, never in the dispatcher's step: no
// message waits for the model. All that must survive a stop is stored; when to
// try again is not, so a start tries at once.

const (
	// sortTries is how often the model is asked about one talk or title.
	sortTries = 3
	// sortLimit is how long one call may take.
	sortLimit = time.Minute
	// sortAlert is after how many talks in a row without the model Health says so.
	sortAlert = 3

	headSaid, tailSaid = 10, 20 // what is read of a talk for the model
)

// sortWaits is how long after the first and the second failed call the next is
// made.
var sortWaits = [sortTries - 1]time.Duration{2 * time.Minute, 10 * time.Minute}

// SortProblem says when the model has not sorted the last talks, for Health.
func (g *Gateway) SortProblem() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unsorted < sortAlert {
		return nil
	}
	return fmt.Errorf("the model that sorts the iOS app's talks has failed for the last %d, which got topics with their first words: %s",
		g.unsorted, g.whyUnsorted)
}

// judged counts the talks in a row that the model didn't sort.
func (g *Gateway) judged(failed string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if failed == "" {
		g.unsorted = 0
		return
	}
	g.unsorted++
	g.whyUnsorted = failed
}

// judge asks the model about what was said. why says in a few words why it
// failed, and last that another try can only fail too.
func (o *dispatcher) judge(input string) (v talksort.Verdict, model string, cost float64, why string, last bool, err error) {
	d, err := setup.FromResources(o.g.ctx, o.g.cfg.DB.Read()) // each time: it may have changed
	if err != nil {
		return v, "", 0, "the settings can't be read", false, err
	}
	model = cmp.Or(d.Topics.Model, talksort.DefaultModel)
	ctx, cancel := context.WithTimeout(o.g.ctx, o.g.cfg.SortLimit) // the call's alone
	defer cancel()
	answer, cost, err := o.g.cfg.Sorter(ctx, model, talksort.System, input)
	switch {
	case err == nil:
		if v, err = talksort.Parse(answer); err != nil {
			return v, model, cost, "its answer was not the JSON that was asked for", false, err
		}
		return v, model, cost, "", false, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return v, model, cost, "it gave no answer in time", false, err
	case errors.Is(err, claudeauth.ErrCredential):
		return v, model, cost, "the Claude credential can't be read", true, err
	case errors.Is(err, headless.ErrNotFound):
		return v, model, cost, "Claude Code is not installed or can't run on the server", true, err
	}
	if re, ok := errors.AsType[*headless.ResultError](err); ok && re.APIErrorStatus == 401 {
		return v, model, cost, "the Claude sign-in is missing or has expired", true, err
	}
	return v, model, cost, "the call failed", false, err
}

// sortEnded gives the talks that have ended their topics, those that are due.
func (o *dispatcher) sortEnded(ctx context.Context) error {
	ended, err := o.g.cfg.App.Ended(ctx, o.operator)
	if err != nil {
		return err
	}
	for _, talk := range ended {
		if o.g.ctx.Err() != nil {
			return nil //nolint:nilerr // stopping
		}
		if time.Now().Before(o.again[talk]) {
			continue
		}
		if err := o.sortTalk(ctx, talk); err != nil {
			return err
		}
	}
	return nil
}

// sortTalk gives a talk that has ended its topic. When the model can't be
// asked, or there is none, it is a topic of its own with the talk's first words
// as the title.
func (o *dispatcher) sortTalk(ctx context.Context, talk int64) error {
	said, err := o.g.cfg.App.Spoken(ctx, o.operator, talk, false, headSaid, tailSaid)
	if err != nil {
		return err
	}
	if o.g.cfg.Sorter == nil {
		return o.settle(ctx, talk, applog.Sorting{Keep: true})
	}
	input := talksort.Input(sayLines(said))
	if input == "" {
		return o.settle(ctx, talk, applog.Sorting{Why: "Nothing was said."})
	}
	// Counted before the call, so that one that takes wisp down with it doesn't
	// come back for ever.
	tries, err := o.g.cfg.App.TalkTries(ctx, o.operator, talk)
	if err != nil {
		return err
	}
	if tries >= sortTries {
		return o.unjudged(ctx, talk, "", 0, "wisp stopped during the calls")
	}
	err = o.g.cfg.App.Write(ctx, o.operator, func(tx *applog.Tx) error {
		tries, err = tx.TryTalk(talk)
		return err
	})
	if errors.Is(err, applog.ErrTalkState) {
		return nil
	}
	if err != nil {
		return err
	}
	v, model, cost, why, last, err := o.judge(input)
	switch {
	case err == nil:
		delete(o.again, talk)
		if err := o.settle(ctx, talk, applog.Sorting{Keep: v.Keep, Title: v.Title, Why: v.Why, Model: model, Cost: cost}); err != nil {
			return err
		}
		o.g.judged("")
		return nil
	case o.g.ctx.Err() != nil:
		return nil //nolint:nilerr // stopping
	}
	o.g.log.Warn("iosapp: sort a talk", "operator", o.operator, "try", tries, "err", err)
	if tries < sortTries && !last {
		o.again[talk] = time.Now().Add(o.g.cfg.SortWaits[tries-1])
		return o.g.cfg.App.Write(ctx, o.operator, func(tx *applog.Tx) error { return tx.TalkCost(talk, cost) })
	}
	return o.unjudged(ctx, talk, model, cost, why)
}

// unjudged gives a talk that the model didn't sort a topic of its own.
func (o *dispatcher) unjudged(ctx context.Context, talk int64, model string, cost float64, why string) error {
	delete(o.again, talk)
	if err := o.settle(ctx, talk, applog.Sorting{Keep: true, Why: "The model could not sort it: " + why + ".", Model: model, Cost: cost}); err != nil {
		return err
	}
	o.g.judged(why)
	return nil
}

// settle sorts a talk, once, and tells the brain of the places its open
// questions have from now on. Without a title it takes the talk's first words.
func (o *dispatcher) settle(ctx context.Context, talk int64, s applog.Sorting) error {
	var topic int64
	var notes []string
	err := o.g.cfg.App.Write(ctx, o.operator, func(tx *applog.Tx) error {
		first, err := tx.FirstSaid(talk)
		if err != nil && !errors.Is(err, applog.ErrNoRow) {
			return err
		}
		if notes, err = tx.TalkNotes(talk); err != nil {
			return err
		}
		sorting := s
		if sorting.Title == "" {
			sorting.Title = firstWords(first)
		}
		topic, err = tx.SortTalk(talk, sorting)
		return err
	})
	if errors.Is(err, applog.ErrTalkState) {
		return nil
	}
	if err != nil || topic == 0 {
		return err
	}
	// The topic shows the talk's questions from now on. After a stop at this point
	// closeDeliveries finds them.
	for _, note := range notes {
		is, open, err := o.g.question(ctx, o.operator, note)
		if err != nil {
			o.g.log.Warn("iosapp: look up a note", "operator", o.operator, "err", err)
			is, open = true, true
		}
		if is && open {
			o.report(shown{note, front.InChat(front.SourceApp, topic), false})
		}
	}
	return nil
}

// nameTopics has the model name the topics that the operator made without a
// title, once each, after their first answer.
func (o *dispatcher) nameTopics(ctx context.Context) error {
	if o.g.cfg.Sorter == nil {
		return nil
	}
	topics, err := o.g.cfg.App.ToName(ctx, o.operator)
	if err != nil {
		return err
	}
	for _, topic := range topics {
		if o.g.ctx.Err() != nil {
			return nil //nolint:nilerr // stopping
		}
		if time.Now().Before(o.againName[topic]) {
			continue
		}
		said, err := o.g.cfg.App.Spoken(ctx, o.operator, topic, true, headSaid, tailSaid)
		if err != nil {
			return err
		}
		input := talksort.Input(sayLines(said))
		if input == "" {
			continue
		}
		tries, err := o.g.cfg.App.TryName(ctx, o.operator, topic)
		if errors.Is(err, applog.ErrTalkState) {
			continue // named or deleted meanwhile
		}
		if err != nil {
			return err
		}
		title := ""
		if tries <= sortTries {
			v, _, cost, _, last, err := o.judge(input)
			switch {
			case o.g.ctx.Err() != nil:
				return nil //nolint:nilerr // stopping
			case err == nil:
				title = v.Title
				o.g.log.Debug("iosapp: named a topic", "operator", o.operator, "cost_usd", cost)
			default:
				o.g.log.Warn("iosapp: name a topic", "operator", o.operator, "try", tries, "err", err)
				if tries < sortTries && !last {
					o.againName[topic] = time.Now().Add(o.g.cfg.SortWaits[tries-1])
					continue
				}
			}
		}
		delete(o.againName, topic)
		if err := o.g.cfg.App.Name(ctx, o.operator, topic, title); err != nil {
			return err
		}
	}
	return nil
}

// sayLines are rows as the model is told of them.
func sayLines(rows []applog.Row) []talksort.Line {
	out := make([]talksort.Line, len(rows))
	for i, r := range rows {
		out[i] = talksort.Line{Own: r.From == applog.FromAssistant, Text: r.Text}
		if r.Attachment != nil && r.Transcript == "" {
			out[i].Files = []string{r.Attachment.Name}
		}
	}
	return out
}
