package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Job is the home of a brain job: where in the app it was asked, and so where
// its answers go (docs/ios-app.md, "Answers stay in the app").
type Job struct {
	Source string // the app's source it was asked on
	Row    int64  // the operator's message; retention may have removed it. 0: not known
	Chat   int64
	// AskedOut is the row of the job's question that was asked outside the app
	// too, until the operator's next words for the job; 0 when there is none.
	AskedOut int64
}

const jobQuery = `SELECT source, message, chat, asked_out FROM app_jobs WHERE operator = ? AND thread = ?`

func loadJob(row *sql.Row) (j Job, err error) {
	return j, noRow(row.Scan(&j.Source, &j.Row, &j.Chat, &j.AskedOut))
}

// Job returns the home of the operator's job; ErrNoRow when it has none.
func (l *Log) Job(ctx context.Context, operator, thread string) (Job, error) {
	j, err := loadJob(l.db.Read().QueryRowContext(ctx, jobQuery, operator, thread))
	if err != nil && !errors.Is(err, ErrNoRow) {
		return Job{}, fmt.Errorf("applog: %w", err)
	}
	return j, err
}

// Job is Log.Job within a write.
func (t *Tx) Job(thread string) (Job, error) {
	return loadJob(t.tx.QueryRowContext(t.ctx, jobQuery, t.operator, thread))
}

// SetJob makes j the home of a job.
func (t *Tx) SetJob(thread string, j Job) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_jobs (operator, thread, source, message, chat, asked_out) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (operator, thread) DO UPDATE SET source = excluded.source, message = excluded.message,
			chat = excluded.chat, asked_out = excluded.asked_out`, t.operator, thread, j.Source, j.Row, j.Chat, j.AskedOut)
	return err
}

// DropJob takes a job's home away.
func (t *Tx) DropJob(thread string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM app_jobs WHERE operator = ? AND thread = ?`, t.operator, thread)
	return err
}

// Row is Log.Row within a write.
func (t *Tx) Row(id int64) (Row, error) { return loadRow(t.ctx, t.tx, t.operator, id) }

// Operators are those who have a log.
func (l *Log) Operators(ctx context.Context) ([]string, error) { return l.operators(ctx) }
