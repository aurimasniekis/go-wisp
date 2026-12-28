package iosapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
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

// Unseen are the notes of the sessions' open questions that nobody can see any
// more: they were shown only in the app, and no row of theirs is left. One that
// another channel has too stays open there.
func (g *Gateway) Unseen(ctx context.Context, operator string, sessions []brain.SessionView) ([]string, error) {
	var notes []string
	for _, s := range sessions {
		if s.Question == nil || len(s.Question.Seen) == 0 {
			continue
		}
		if slices.ContainsFunc(slices.Collect(maps.Keys(s.Question.Seen)), func(place string) bool { return !front.InApp(place) }) {
			continue
		}
		chats, err := g.cfg.App.Places(ctx, operator, s.Question.Note)
		if err != nil {
			return nil, err
		}
		if len(chats) == 0 {
			notes = append(notes, s.Question.Note)
		}
	}
	return notes, nil
}

// Used says whether the operator ever sent a message from the app.
func (g *Gateway) Used(ctx context.Context, operator string) (bool, error) {
	return g.cfg.App.Used(ctx, operator)
}

// Assign sets the homes of the tasks' jobs. It writes nothing for an operator
// whose jobs have nothing to do with the app.
func (g *Gateway) Assign(ctx context.Context, operator string, tasks ...front.Task) error {
	var change []move
	for _, t := range tasks {
		m := move{Task: t}
		if !fromApp(t) {
			if t.ByOther || t.Forwarded {
				continue // not the operator's own words: they haven't moved
			}
			job := t.Thread
			if t.Source == "" {
				job = t.Job
			}
			if job == "" || t.New == (t.Source != "") {
				continue // no job from before, or a note's for its own job
			}
			j, err := g.cfg.App.Job(ctx, operator, job)
			if errors.Is(err, applog.ErrNoRow) {
				continue
			} else if err != nil {
				return err
			}
			if t.Source != "" {
				// One message, decided once: its first task may clear the question
				// that it answers.
				if slices.ContainsFunc(change, func(o move) bool { return o.Source != "" && o.Re == t.Re && o.Thread == t.Thread }) {
					continue
				}
				if m.over, err = g.over(ctx, operator, j.AskedOut); err != nil {
					return err
				}
				if j.AskedOut != 0 && t.ReplyTo != "" {
					if m.reminds, err = g.reminds(ctx, operator, t.ReplyTo); err != nil {
						return err
					}
				}
			}
		}
		change = append(change, m)
	}
	if len(change) == 0 {
		return nil
	}
	err := g.cfg.App.Write(ctx, operator, func(tx *applog.Tx) error {
		for _, t := range change {
			if err := assign(tx, t); err != nil {
				return err
			}
		}
		return nil
	})
	threads := make([]string, len(change))
	for i, t := range change {
		threads[i] = t.Thread
	}
	g.dispatcher(operator).p.rehome(threads)
	return err
}

// move is a task that may move its job.
type move struct {
	front.Task
	over    int64  // Job.AskedOut, when that question has ended
	reminds string // the question, when the reply is to a reminder of it
}

// over is the row asked when its question has ended, so that nothing answers it
// any more, and 0 otherwise. Retention keeps a row longer than any question
// waits.
func (g *Gateway) over(ctx context.Context, operator string, asked int64) (int64, error) {
	if asked == 0 {
		return 0, nil
	}
	row, err := g.cfg.App.Row(ctx, operator, asked)
	if errors.Is(err, applog.ErrNoRow) {
		return asked, nil
	} else if err != nil {
		return 0, err
	}
	is, open, err := g.question(ctx, operator, row.Re)
	if is && !open {
		return asked, err
	}
	return 0, err
}

// reminds is the question that the brain's note says is still open; "" for
// every other note.
func (g *Gateway) reminds(ctx context.Context, operator, note string) (string, error) {
	var of string
	err := g.cfg.DB.Read().QueryRowContext(ctx, `SELECT COALESCE(json_extract(data, '$.Reminds'), '') FROM items
		WHERE type = 'brain.note' AND +trace = ? AND json_extract(data, '$.ID') = ? LIMIT 1`, operator, note).Scan(&of)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("iosapp: %w", err)
	}
	return of, nil
}

func fromApp(t front.Task) bool {
	return t.Source == front.SourceApp || t.Source == front.SourceAppVoice
}

func assign(tx *applog.Tx, t move) error {
	if fromApp(t.Task) {
		row, err := tx.ByRef(t.Re)
		if errors.Is(err, applog.ErrNoRow) { // retention took it
			row = applog.Row{Chat: applog.QuickChat}
		} else if err != nil {
			return err
		}
		// What was asked outside stays so: over says when that question ended.
		j, err := tx.Job(t.Thread)
		if err != nil && !errors.Is(err, applog.ErrNoRow) {
			return err
		}
		return tx.SetJob(t.Thread, applog.Job{Source: t.Source, Row: row.ID, Chat: row.Chat, Talk: row.Talk, AskedOut: j.AskedOut})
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
	if t.Source == "" {
		j.AskedOut = 0
	} else {
		// Words from elsewhere take the job there, unless they can answer the
		// question that was asked in both places. While it is open it stays
		// asked there: they may not have answered it.
		if j.AskedOut == t.over {
			j.AskedOut = 0
		}
		answers, err := answersCopy(tx, j, t)
		if err != nil {
			return err
		}
		if !answers {
			return tx.DropJob(t.Thread)
		}
	}
	return tx.SetJob(t.Thread, j)
}

// answersCopy says that t can be the answer to the job's question that was
// asked outside the app too: a reply names what it answers.
func answersCopy(tx *applog.Tx, j applog.Job, t move) (bool, error) {
	if j.AskedOut == 0 || t.ReplyTo == "" {
		return j.AskedOut != 0, nil
	}
	row, err := tx.Row(j.AskedOut)
	if errors.Is(err, applog.ErrNoRow) {
		return false, nil
	}
	return row.Re == t.ReplyTo || row.Re == t.reminds, err
}
