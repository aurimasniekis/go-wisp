package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// What the sorting and naming of talks by a model needs, and what shows it to
// the operator (docs/ios-app.md, "Sorting and naming a talk").

// sayQuery is what a talk or a topic has of the operator and the assistant.
const (
	talkSays = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_of_talk
		WHERE operator = ? AND talk = ? AND talk <> 0 AND kind = 'message' AND sender <> 'system' ORDER BY id`
	topicSays = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_topic_talk
		WHERE operator = ? AND topic = ? AND topic <> 0 AND kind = 'message' AND sender <> 'system' ORDER BY id`
)

// Spoken returns the first head and the last tail messages of a talk, or with
// topic of a topic, oldest first, with their files.
func (l *Log) Spoken(ctx context.Context, operator string, id int64, topic bool, head, tail int) (out []Row, err error) {
	query := talkSays
	if topic {
		query = topicSays
	}
	err = l.db.ReadTx(ctx, "applog.said", func(tx *store.Tx) error {
		if out, err = queryRows(ctx, tx, query+` LIMIT ?`, operator, id, head); err != nil {
			return err
		}
		last, err := queryRows(ctx, tx, query+` DESC LIMIT ?`, operator, id, tail)
		if err != nil {
			return err
		}
		slices.Reverse(last)
		for _, r := range last {
			if len(out) == 0 || r.ID > out[len(out)-1].ID {
				out = append(out, r)
			}
		}
		for i := range out {
			if err := withFiles(ctx, tx, operator, &out[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return out, nil
}

// TryTalk counts a call to the model about an ended talk before it is made, and
// returns how many there are with it; ErrTalkState when the talk isn't waiting
// to be sorted.
func (t *Tx) TryTalk(id int64) (tries int, err error) {
	err = t.tx.QueryRowContext(t.ctx, `UPDATE app_talks SET tries = tries + 1 WHERE operator = ? AND id = ? AND state = 'ended' RETURNING tries`,
		t.operator, id).Scan(&tries)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrTalkState
	}
	return tries, err
}

// TalkCost adds what a call about a talk cost that didn't sort it.
func (t *Tx) TalkCost(id int64, cost float64) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE app_talks SET cost = cost + ? WHERE operator = ? AND id = ?`, cost, t.operator, id)
	return err
}

// TalkTries returns how often the model was asked about a talk.
func (l *Log) TalkTries(ctx context.Context, operator string, id int64) (tries int, err error) {
	err = l.db.Read().QueryRowContext(ctx, `SELECT tries FROM app_talks WHERE operator = ? AND id = ?`, operator, id).Scan(&tries)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("applog: %w", err)
	}
	return tries, nil
}

// FirstTitle gives a topic that has no title one that the server made. It
// changes nothing on one that has a title by then.
func (l *Log) FirstTitle(ctx context.Context, operator string, topic int64, title string) error {
	_, err := l.transact(ctx, l.db, "applog.name", operator, func(t *Tx) error {
		var none bool
		err := t.tx.QueryRowContext(t.ctx, `SELECT title = '' AND named_by = ? AND deleted_at IS NULL FROM app_chats WHERE operator = ? AND id = ?`,
			NamedByServer, t.operator, topic).Scan(&none)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !none {
			return nil
		}
		if err != nil {
			return err
		}
		return t.setTopic(topic, `title = ?`, title)
	})
	return err
}

// ToName returns the topics that want a title of the model and have an answer.
func (l *Log) ToName(ctx context.Context, operator string) (topics []int64, err error) {
	err = l.db.ReadTx(ctx, "applog.toname", func(tx *store.Tx) error {
		topics, err = queryIDs(ctx, tx, `SELECT c.id FROM app_chats c WHERE c.operator = ? AND c.naming IS NOT NULL AND c.deleted_at IS NULL
			AND c.title <> '' AND EXISTS (SELECT 1 FROM app_messages m INDEXED BY app_messages_topic_talk
				WHERE m.operator = c.operator AND m.topic = c.id AND m.topic <> 0 AND m.kind = 'message' AND m.sender = 'assistant')
			ORDER BY c.id`, operator)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return topics, nil
}

// TryName counts a call to the model about a topic's title before it is made,
// and returns how many there are with it; ErrTalkState when no title is wanted.
func (l *Log) TryName(ctx context.Context, operator string, topic int64) (tries int, err error) {
	_, err = l.transact(ctx, l.db, "applog.name", operator, func(t *Tx) error {
		err := t.tx.QueryRowContext(t.ctx, `UPDATE app_chats SET naming = naming + 1
			WHERE operator = ? AND id = ? AND naming IS NOT NULL AND deleted_at IS NULL RETURNING naming`, t.operator, topic).Scan(&tries)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTalkState
		}
		return err
	})
	return tries, err
}

// Name ends the wish for a title: with one, the topic gets it, unless the
// operator has named it meanwhile.
func (l *Log) Name(ctx context.Context, operator string, topic int64, title string) error {
	_, err := l.transact(ctx, l.db, "applog.name", operator, func(t *Tx) error {
		var theirs bool
		err := t.tx.QueryRowContext(t.ctx, `SELECT named_by <> ? OR title = ? FROM app_chats
			WHERE operator = ? AND id = ? AND naming IS NOT NULL AND deleted_at IS NULL`, NamedByServer, title, t.operator, topic).Scan(&theirs)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_chats SET naming = NULL WHERE operator = ? AND id = ?`, t.operator, topic); err != nil {
			return err
		}
		if theirs || title == "" {
			return nil
		}
		return t.setTopic(topic, `title = ?`, title)
	})
	return err
}

// SortedTalk is an ended talk as the console shows it.
type SortedTalk struct {
	ID      int64
	State   string // TalkEnded while it waits, else TalkSorted
	EndedAt time.Time
	Topic   int64
	Title   string // as it was sorted
	Keep    bool
	Why     string
	Model   string
	Cost    float64
	Tries   int
}

// Talks returns the newest ended talks, the last one first.
func (l *Log) Talks(ctx context.Context, operator string, limit int) (out []SortedTalk, err error) {
	err = l.db.ReadTx(ctx, "applog.talks", func(tx *store.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, state, ended_at, topic, title, COALESCE(keep, 0), why, model, cost, tries
			FROM app_talks WHERE operator = ? AND state <> 'open' ORDER BY id DESC LIMIT ?`, operator, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k SortedTalk
			var ended sql.NullInt64
			if err := rows.Scan(&k.ID, &k.State, &ended, &k.Topic, &k.Title, &k.Keep, &k.Why, &k.Model, &k.Cost, &k.Tries); err != nil {
				return err
			}
			if ended.Valid {
				k.EndedAt = fromMillis(ended.Int64)
			}
			out = append(out, k)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return out, nil
}
