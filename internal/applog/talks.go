package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// What the app's gateway needs to end a talk and to tell the Front of one
// (docs/ios-app.md, "The end of a talk" and "What the Front is told").

// How long a talk has to be quiet before it ends.
const (
	DefaultQuiet = 30 * time.Minute
	MinQuiet     = 5 * time.Minute
	MaxQuiet     = 24 * time.Hour
)

// TopicSettings are the settings/topics document.
type TopicSettings struct {
	// Quiet ends a talk in the app's Quick Chat after this long without a message
	// in it; DefaultQuiet when zero.
	Quiet time.Duration `yaml:"quiet" json:"quiet,omitempty"`
	// Model sorts and names talks; talksort.DefaultModel when empty.
	Model string `yaml:"model" json:"model,omitempty"`
}

// Validate reports a time out of its limits.
func (s TopicSettings) Validate() error {
	if s.Quiet != 0 && (s.Quiet < MinQuiet || s.Quiet > MaxQuiet) {
		return fmt.Errorf("topics: quiet %v: use 5m to 24h", s.Quiet)
	}
	return nil
}

// Still is how still the running talk is.
type Still struct {
	Talk int64
	// Quiet is how long ago its newest message was stored, of either side, and Own
	// how long ago the operator's was.
	Quiet, Own time.Duration
	Waits      bool // a message of it is queued or taken
}

// Hold is how long after the operator's last message in it a talk can go on at
// most.
const Hold = 6 * time.Hour

// Over says whether the time of a talk is up that is over once it is quiet for
// that long: it is, or the operator has said nothing for Hold, whatever the
// assistant said since.
func (s Still) Over(quiet time.Duration) bool {
	return !s.Waits && (s.Quiet >= quiet || s.Own >= max(Hold, quiet))
}

// stillQuery is of the talk's messages when the newest was stored, and the last
// one that was stored while the clock was ahead; then the same of the
// operator's.
const (
	stillQuery = `SELECT MAX(stored_at) FILTER (WHERE stored_at <= ?1), MAX(id) FILTER (WHERE stored_at > ?1),
		MAX(stored_at) FILTER (WHERE stored_at <= ?1 AND sender = 'operator'), MAX(id) FILTER (WHERE stored_at > ?1 AND sender = 'operator')
		FROM app_messages INDEXED BY app_messages_of_talk WHERE operator = ?2 AND talk = ?3 AND talk <> 0 AND kind = 'message'`
	talkWaitsQuery = `SELECT EXISTS (SELECT 1 FROM app_messages INDEXED BY app_messages_open
		WHERE operator = ? AND state IN ('queued', 'taken') AND talk = ?)`
	openTalkQuery = `SELECT id FROM app_talks WHERE operator = ? AND state = 'open'`
)

func still(ctx context.Context, tx *store.Tx, operator string, now time.Time) (s Still, err error) {
	if err := tx.QueryRowContext(ctx, openTalkQuery, operator).Scan(&s.Talk); err != nil {
		return Still{}, noRow(err)
	}
	var newest, ahead, own, ownAhead sql.NullInt64
	if err := tx.QueryRowContext(ctx, stillQuery, now.UnixMilli(), operator, s.Talk).Scan(&newest, &ahead, &own, &ownAhead); err != nil {
		return Still{}, err
	}
	since := func(stored, ahead sql.NullInt64) (time.Duration, error) {
		quiet := time.Duration(math.MaxInt64) // without a row, which retention took
		if stored.Valid {
			quiet = now.Sub(fromMillis(stored.Int64))
		}
		if ahead.Valid {
			at, err := storedBy(ctx, tx, operator, ahead.Int64, now.Add(time.Hour), now)
			if err != nil {
				return 0, err
			}
			quiet = min(quiet, now.Sub(at))
		}
		return quiet, nil
	}
	if s.Quiet, err = since(newest, ahead); err != nil {
		return Still{}, err
	}
	if s.Own, err = since(own, ownAhead); err != nil {
		return Still{}, err
	}
	err = tx.QueryRowContext(ctx, talkWaitsQuery, operator, s.Talk).Scan(&s.Waits)
	return s, err
}

// Still says how still the running talk is; ErrNoRow when none runs.
func (l *Log) Still(ctx context.Context, operator string) (s Still, err error) {
	err = l.db.ReadTx(ctx, "applog.still", func(tx *store.Tx) error {
		s, err = still(ctx, tx, operator, l.now())
		return err
	})
	if err != nil {
		return Still{}, fmt.Errorf("applog: %w", err)
	}
	return s, nil
}

// EndQuiet ends the running talk if it is still the one with this id and is over
// by Still.Over; else ErrTalkState. A message that
// comes at the same moment is stored before that, and keeps it going, or after
// it, and begins another talk.
func (l *Log) EndQuiet(ctx context.Context, operator string, talk int64, quiet time.Duration) error {
	_, err := l.transact(ctx, l.db, "applog.end", operator, func(t *Tx) error {
		s, err := still(t.ctx, t.tx, t.operator, t.now)
		if err != nil {
			return err
		}
		if s.Talk != talk || !s.Over(quiet) {
			return ErrTalkState
		}
		return t.EndTalk(talk)
	})
	return err
}

// Ended returns the talks that have ended and have no topic yet, by id.
func (l *Log) Ended(ctx context.Context, operator string) (talks []int64, err error) {
	err = l.db.ReadTx(ctx, "applog.ended", func(tx *store.Tx) error {
		talks, err = queryIDs(ctx, tx, `SELECT id FROM app_talks WHERE operator = ? AND state = 'ended' ORDER BY id`, operator)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return talks, nil
}

const firstSaidQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_of_talk
	WHERE operator = ? AND talk = ? AND talk <> 0 AND kind = 'message' AND sender = 'operator' ORDER BY id LIMIT 1`

// FirstSaid returns the message that began a talk, with its file; ErrNoRow when
// it is gone.
func (t *Tx) FirstSaid(talk int64) (Row, error) {
	r, err := scanRow(t.tx.QueryRowContext(t.ctx, firstSaidQuery, t.operator, talk))
	if err != nil {
		return Row{}, noRow(err)
	}
	return r, withFiles(t.ctx, t.tx, t.operator, &r)
}

const talkNotesQuery = `SELECT DISTINCT re FROM app_messages INDEXED BY app_messages_of_talk
	WHERE operator = ? AND talk = ? AND talk <> 0 AND kind = 'message' AND sender = 'assistant' AND re <> ''`

// TalkNotes returns what the assistant's messages in a talk answer: the Front's
// ids of messages and of the brain's notes.
func (t *Tx) TalkNotes(talk int64) ([]string, error) {
	return queryStrings(t.ctx, t.tx, talkNotesQuery, t.operator, talk)
}

func queryStrings(ctx context.Context, tx *store.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// said are the messages that have been dealt with: neither one that waits, nor
// one that failed, nor a line of the server's.
const (
	saidBefore     = ` AND id < ? AND kind = 'message' AND sender <> 'system' AND state NOT IN ('queued', 'taken', 'failed') ORDER BY id DESC LIMIT ?`
	talkSaidQuery  = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_of_talk WHERE operator = ? AND talk = ? AND talk <> 0` + saidBefore
	topicSaidQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_topic_talk WHERE operator = ? AND topic = ? AND topic <> 0` + saidBefore
	talkBefore     = `SELECT ` + talkColumns + ` FROM app_talks WHERE operator = ? AND id < ? ORDER BY id DESC LIMIT 1`

	topicJobsQuery = `SELECT thread FROM app_jobs WHERE operator = ?1 AND
		(chat = ?2 OR talk IN (SELECT id FROM app_talks WHERE operator = ?1 AND topic = ?2)) ORDER BY message DESC, thread DESC`
	talkJobsQuery = `SELECT thread FROM app_jobs WHERE operator = ? AND talk = ? AND talk <> 0 ORDER BY message DESC, thread DESC`
)

// Told is what was said in a topic or a talk.
type Told struct {
	Talk  int64 // of a talk
	Title string
	Small bool
	Rows  []Row    // the newest, oldest first, with their files
	Jobs  []string // asked there, the last one first
}

// Before returns what was said before the row, at most n messages: in its topic
// when it was written in one, else in its talk. Where nothing was, before is what
// was said in the talk before that one, when that ended no longer ago than within,
// at most m messages.
func (l *Log) Before(ctx context.Context, operator string, row Row, n int, within time.Duration, m int) (told Told, before *Told, err error) {
	err = l.db.ReadTx(ctx, "applog.before", func(tx *store.Tx) error {
		told, before = Told{Talk: row.Talk}, nil
		of := func(query string, id int64, n int) ([]Row, error) {
			rows, err := queryRows(ctx, tx, query, operator, id, row.ID, n)
			if err != nil {
				return nil, err
			}
			slices.Reverse(rows)
			for i := range rows {
				if err := withFiles(ctx, tx, operator, &rows[i]); err != nil {
					return nil, err
				}
			}
			return rows, nil
		}
		var err error
		if row.Chat != QuickChat {
			c, err := loadChat(ctx, tx, operator, row.Chat)
			if err != nil {
				return err
			}
			told.Title, told.Small = c.Topic.Title, c.Topic.Small
			if told.Rows, err = of(topicSaidQuery, row.Chat, n); err != nil {
				return err
			}
			told.Jobs, err = queryStrings(ctx, tx, topicJobsQuery, operator, row.Chat)
			return err
		}
		if row.Talk == 0 {
			return nil
		}
		if told.Rows, err = of(talkSaidQuery, row.Talk, n); err != nil {
			return err
		}
		if len(told.Rows) > 0 {
			told.Jobs, err = queryStrings(ctx, tx, talkJobsQuery, operator, row.Talk)
			return err
		}
		k, err := scanTalk(tx.QueryRowContext(ctx, talkBefore, operator, row.Talk))
		if err != nil {
			if errors.Is(err, ErrNoRow) {
				return nil
			}
			return err
		}
		if k.State == TalkOpen || l.now().Sub(k.EndedAt) > within {
			return nil
		}
		b := Told{Talk: k.ID}
		if k.Topic != 0 {
			c, err := loadChat(ctx, tx, operator, k.Topic)
			if err != nil {
				return err
			}
			b.Title, b.Small = c.Topic.Title, c.Topic.Small
		}
		if b.Rows, err = of(talkSaidQuery, k.ID, m); err != nil || len(b.Rows) == 0 {
			return err
		}
		before = &b
		return nil
	})
	if err != nil {
		return Told{}, nil, fmt.Errorf("applog: %w", err)
	}
	return told, before, nil
}

// TopicOf returns the topic of a talk; 0 while it has none.
func (l *Log) TopicOf(ctx context.Context, operator string, talk int64) (topic int64, err error) {
	err = l.db.Read().QueryRowContext(ctx, `SELECT topic FROM app_talks WHERE operator = ? AND id = ?`, operator, talk).Scan(&topic)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("applog: %w", err)
	}
	return topic, nil
}

// TalkJobs returns the brain's jobs that were asked in a talk.
func (l *Log) TalkJobs(ctx context.Context, operator string, talk int64) (jobs []string, err error) {
	err = l.db.ReadTx(ctx, "applog.jobs", func(tx *store.Tx) error {
		jobs, err = queryStrings(ctx, tx, talkJobsQuery, operator, talk)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return jobs, nil
}
