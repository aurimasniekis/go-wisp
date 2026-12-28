package iosapp

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// The end of a talk in the Quick Chat, and what the Front is told of a chat
// (docs/ios-app.md, "The end of a talk" and "What the Front is told").

const (
	// talkEvery is how often a running talk is looked at.
	talkEvery = time.Minute
	// titleWords is the longest title made of a talk's first words, in code points.
	titleWords = 40

	// The Front is told contextLines messages of a topic or a talk, and
	// beforeLines of the talk before when that ended within beforeAge: each cut
	// to lineChars, and in all no more than contextChars and beforeChars.
	contextLines = 12
	contextChars = 4000
	contextJobs  = 3
	beforeLines  = 6
	beforeChars  = 1500
	beforeAge    = 24 * time.Hour
	lineChars    = 300
	contextWait  = 5 * time.Second
)

// watch ends the operator's talks, until a stop. All it goes by is stored, so a
// stop loses nothing.
func (o *dispatcher) watch() {
	t := time.NewTicker(o.g.cfg.TalkEvery)
	defer t.Stop()
	for {
		select {
		case <-o.g.ctx.Done():
			return
		case <-t.C:
		}
		if err := o.endTalk(o.g.ctx); err != nil && o.g.ctx.Err() == nil {
			o.g.log.Warn("iosapp: the end of a talk; trying again", "operator", o.operator, "err", err)
		}
	}
}

// endTalk ends the running talk if it is over, and gives those that have ended
// their topics.
func (o *dispatcher) endTalk(ctx context.Context) error {
	// What a stop came between.
	ended, err := o.g.cfg.App.Ended(ctx, o.operator)
	if err != nil {
		return err
	}
	for _, talk := range ended {
		if err := o.sortTalk(ctx, talk); err != nil {
			return err
		}
	}
	s, err := o.g.cfg.App.Still(ctx, o.operator)
	if errors.Is(err, applog.ErrNoRow) {
		return nil
	}
	if err != nil || !s.Over(applog.MinQuiet) {
		return err
	}
	d, err := setup.FromResources(ctx, o.g.cfg.DB.Read()) // each time: it may have changed
	if err != nil {
		return err
	}
	quiet := cmp.Or(d.Topics.Quiet, applog.DefaultQuiet)
	if !s.Over(quiet) {
		return nil
	}
	if s.Own < applog.Hold {
		if works, err := o.atWork(ctx, s.Talk); err != nil || works {
			return err
		}
	}
	err = o.g.cfg.App.EndQuiet(ctx, o.operator, s.Talk, quiet)
	if errors.Is(err, applog.ErrTalkState) {
		return nil // something was said meanwhile
	}
	if err != nil {
		return err
	}
	return o.sortTalk(ctx, s.Talk)
}

// atWork says whether something is still to come for a talk, or whether that
// can't be known yet, as after a start. A timer, a subscription and a watch don't
// count: their news comes to the talk's topic.
func (o *dispatcher) atWork(ctx context.Context, talk int64) (bool, error) {
	if !o.settled.Load() {
		return true, nil
	}
	jobs, err := o.g.cfg.App.TalkJobs(ctx, o.operator, talk)
	if err != nil {
		return false, err
	}
	// The sessions before the notes: a job that is done has told its note by then.
	sessions, ok := o.a.Sessions(o.operator)
	if !ok {
		return true, nil
	}
	for _, s := range sessions {
		if slices.Contains(jobs, s.Thread) && busy(s) {
			return true, nil
		}
	}
	if o.p.noted(jobs) {
		return true, nil
	}
	o.mu.Lock()
	waiting := slices.Clone(o.waiting)
	o.mu.Unlock()
	for _, d := range waiting {
		if d.Job != "" {
			if slices.Contains(jobs, d.Job) {
				return true, nil
			}
			continue
		}
		row, err := o.g.cfg.App.ByRef(ctx, o.operator, d.Re)
		if err != nil && !errors.Is(err, applog.ErrNoRow) {
			return false, err
		}
		if row.Talk == talk {
			return true, nil
		}
	}
	return false, nil
}

// busy says whether a job has a turn that runs, waits or is tried again, an
// open question or a live worker.
func busy(s brain.SessionView) bool {
	return s.State == brain.StateActive || s.State == brain.StateQueued || len(s.Pending) > 0 || !s.RetryAt.IsZero() ||
		s.Question != nil || len(s.Workers) > 0
}

// sortTalk gives a talk that has ended a topic of its own, which has its first
// words as the title.
func (o *dispatcher) sortTalk(ctx context.Context, talk int64) error {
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
		topic, err = tx.SortTalk(talk, applog.Sorting{Keep: true, Title: firstWords(first)})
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

// Asks says whether one of the brain's notes is a question that is still open.
func (g *Gateway) Asks(ctx context.Context, operator string, notes []string) (bool, error) {
	for _, note := range notes {
		if is, open, err := g.question(ctx, operator, note); err != nil || is && open {
			return true, err
		}
	}
	return false, nil
}

// firstWords is a title made of a talk's first message: its first words, or what
// file it is.
func firstWords(r applog.Row) string {
	words := strings.Join(strings.FieldsFunc(r.Text, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }), " ")
	if words != "" {
		return clip(words, titleWords)
	}
	if f := r.Attachment; f != nil {
		switch f.Kind {
		case appfiles.KindVoice:
			return "Voice message"
		case appfiles.KindPhoto:
			return "Photo"
		}
		if name := firstWords(applog.Row{Text: f.Name}); f.Name != "" {
			return name
		}
	}
	return "Talk"
}

// clip cuts s to at most most code points, at a word when there is one.
func clip(s string, most int) string {
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	return strings.TrimRight(s[:words(s, most-1)], " ") + "…"
}

// context is what the Front may have to be told of the chat a message is written
// in. Without it the message goes all the same.
func (o *dispatcher) context(ctx context.Context, row applog.Row) *front.Context {
	if row.Chat == applog.QuickChat && row.Talk == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, contextWait)
	defer cancel()
	told, before, err := o.g.cfg.App.Before(ctx, o.operator, row, contextLines, beforeAge, beforeLines)
	if err != nil {
		o.g.log.Warn("iosapp: read what was said before; the message goes without", "operator", o.operator, "err", err)
		return nil
	}
	c := &front.Context{Key: talkKey(told.Talk), Lines: lines(told.Rows, contextChars)}
	if row.Chat != applog.QuickChat {
		c.Key, c.Topic, c.Title, c.Small = front.InChat("topic", row.Chat), true, told.Title, told.Small
	}
	// What was written in the topic is of no talk (0), and talkKey would name
	// the first one.
	if len(told.Rows) > 0 && told.Rows[0].Talk != 0 && !slices.ContainsFunc(told.Rows, func(r applog.Row) bool { return r.Talk != told.Rows[0].Talk }) {
		c.Talk = talkKey(told.Rows[0].Talk)
	}
	if len(told.Jobs) > 0 {
		sessions, _ := o.a.Sessions(o.operator)
		for _, job := range told.Jobs {
			if len(c.Jobs) < contextJobs && slices.ContainsFunc(sessions, func(s brain.SessionView) bool { return s.Thread == job }) {
				c.Jobs = append(c.Jobs, job)
			}
		}
	}
	if before != nil {
		c.Before = &front.Context{Key: talkKey(before.Talk), Topic: before.Title != "", Title: before.Title, Lines: lines(before.Rows, beforeChars)}
	}
	return c
}

func talkKey(talk int64) string { return front.InChat("talk", talk) }

// lines are the newest of the rows whose texts are at most most code points
// together.
func lines(rows []applog.Row, most int) (out []front.ContextLine) {
	for _, r := range slices.Backward(rows) {
		l := front.ContextLine{Own: r.From == applog.FromAssistant, At: r.At, Text: r.Text}
		if r.Attachment != nil && r.Transcript == "" {
			l.Text = strings.TrimSpace(l.Text + "\n" + fileLine(*r.Attachment))
		}
		if l.Text = clip(l.Text, lineChars); l.Text == "" {
			continue
		}
		if most -= utf8.RuneCountInString(l.Text); most < 0 {
			break
		}
		out = append(out, l)
	}
	slices.Reverse(out)
	return out
}
