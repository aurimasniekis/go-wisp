package iosapp

import (
	"context"
	"errors"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// The homes of the brain's jobs (docs/ios-app.md, "Answers stay in the app"):
// what was asked in the app is answered there. Both calls come in the
// assistants' turns, so they ask only the log (live.Homes).

// Home is the app's source the job was asked on; "" when it has no home.
func (g *Gateway) Home(ctx context.Context, operator, job string) (string, error) {
	j, err := g.cfg.App.Job(ctx, operator, job)
	if errors.Is(err, applog.ErrNoRow) {
		return "", nil
	}
	return j.Source, err
}

// Assign sets the homes of the tasks' jobs. It writes nothing for an operator
// whose jobs have nothing to do with the app.
func (g *Gateway) Assign(ctx context.Context, operator string, tasks ...front.Task) error {
	var change []front.Task
	for _, t := range tasks {
		if !fromApp(t) {
			job := t.Thread
			if t.Source == "" {
				job = t.Job
			}
			if job == "" || t.New == (t.Source != "") {
				continue // no job from before, or a note's for its own job
			}
			if _, err := g.cfg.App.Job(ctx, operator, job); errors.Is(err, applog.ErrNoRow) {
				continue
			} else if err != nil {
				return err
			}
		}
		change = append(change, t)
	}
	if len(change) == 0 {
		return nil
	}
	return g.cfg.App.Write(ctx, operator, func(tx *applog.Tx) error {
		for _, t := range change {
			if err := assign(tx, t); err != nil {
				return err
			}
		}
		return nil
	})
}

func fromApp(t front.Task) bool {
	return t.Source == front.SourceApp || t.Source == front.SourceAppVoice
}

func assign(tx *applog.Tx, t front.Task) error {
	if fromApp(t) {
		row, err := tx.ByRef(t.Re)
		if errors.Is(err, applog.ErrNoRow) { // retention took it
			row = applog.Row{Chat: applog.QuickChat}
		} else if err != nil {
			return err
		}
		return tx.SetJob(t.Thread, applog.Job{Source: t.Source, Row: row.ID, Chat: row.Chat})
	}
	from := t.Thread
	if t.Source == "" {
		from = t.Job // a new job begun for a note is asked where the note's was
	}
	j, err := tx.Job(from)
	if errors.Is(err, applog.ErrNoRow) {
		return nil
	}
	if err != nil {
		return err
	}
	if t.Source != "" {
		// Words from elsewhere take the job there, unless they answer the
		// question that was asked in both places.
		answers, err := answersCopy(tx, j, t)
		if err != nil {
			return err
		}
		if !answers {
			return tx.DropJob(t.Thread)
		}
	}
	j.AskedOut = 0
	return tx.SetJob(t.Thread, j)
}

// answersCopy says that t can be the answer to the job's question that was
// asked outside the app too: a reply names what it answers.
func answersCopy(tx *applog.Tx, j applog.Job, t front.Task) (bool, error) {
	if j.AskedOut == 0 || t.ReplyTo == "" {
		return j.AskedOut != 0, nil
	}
	row, err := tx.Row(j.AskedOut)
	if errors.Is(err, applog.ErrNoRow) {
		return false, nil
	}
	return row.Re == t.ReplyTo, err
}
