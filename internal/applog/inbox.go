package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// The log as the app's inbox (docs/ios-app.md, "From a send to an answer"):
// what waits for the Front, and what has its answer.

// ref is the Front's id of the message a send gives. A client id is used once,
// so it is never given to another message.
func ref(clientID int64) string { return "app-" + strconv.FormatInt(clientID, 10) }

const sentQuery = `SELECT id, chat, at, file FROM app_sends WHERE operator = ? AND client_id = ?`

func sent(ctx context.Context, tx *store.Tx, operator string, clientID int64) (Accepted, bool, error) {
	a := Accepted{ClientID: clientID}
	var at int64
	var file string
	err := tx.QueryRowContext(ctx, sentQuery, operator, clientID).Scan(&a.ID, &a.Chat, &at, &file)
	if errors.Is(err, sql.ErrNoRows) {
		return Accepted{}, false, nil
	}
	a.At = fromMillis(at)
	a.File = file
	return a, err == nil, err
}

// Sent returns the answer a send with this client id got, if there was one.
func (l *Log) Sent(ctx context.Context, operator string, clientID int64) (a Accepted, ok bool, err error) {
	err = l.db.ReadTx(ctx, "applog.sent", func(tx *store.Tx) error {
		a, ok, err = sent(ctx, tx, operator, clientID)
		return err
	})
	if err != nil {
		return Accepted{}, false, fmt.Errorf("applog: %w", err)
	}
	return a, ok, nil
}

// Senders are the operators whose log has a message sent from the app.
func (l *Log) Senders(ctx context.Context) ([]string, error) {
	rows, err := l.db.Read().QueryContext(ctx, `SELECT operator FROM app_operators o WHERE EXISTS (SELECT 1 FROM app_sends s
		JOIN app_messages m ON m.operator = s.operator AND m.id = s.id WHERE s.operator = o.operator) ORDER BY operator`)
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return nil, fmt.Errorf("applog: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Used says whether the operator ever sent a message from the app. The answers to
// sends are kept for good, and each is written with its message.
func (l *Log) Used(ctx context.Context, operator string) (yes bool, err error) {
	if err := l.db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_sends WHERE operator = ?)`, operator).Scan(&yes); err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return yes, nil
}

// openRowsQuery repeats the condition of app_messages_open, which SQLite can't
// use without it. storedQuery is when the next row was stored whose clock
// wasn't ahead.
const (
	openRowsQuery = `SELECT ` + rowColumns + ` FROM app_messages WHERE operator = ?1 AND id IN (
		SELECT MIN(id) FROM app_messages INDEXED BY app_messages_open
		WHERE operator = ?1 AND state IN ('queued', 'taken') AND sender = 'operator' AND via = '' GROUP BY chat) ORDER BY id`
	storedQuery = `SELECT stored_at FROM app_messages WHERE operator = ? AND id > ? AND stored_at <= ? ORDER BY id LIMIT 1`
)

// OpenRow is a message that waits, and how long ago it was stored.
type OpenRow struct {
	Row
	Age time.Duration
}

// Open returns the oldest message from the app of each chat that is neither done
// nor failed, by id. The ones after it in its chat wait for it.
func (l *Log) Open(ctx context.Context, operator string) (out []OpenRow, err error) {
	err = l.db.ReadTx(ctx, "applog.open", func(tx *store.Tx) error {
		out = nil
		rows, err := queryRows(ctx, tx, openRowsQuery, operator)
		if err != nil {
			return err
		}
		now := l.now()
		for _, r := range rows {
			since, err := storedBy(ctx, tx, operator, r.ID, r.StoredAt, now)
			if err != nil {
				return err
			}
			out = append(out, OpenRow{r, now.Sub(since)})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return out, nil
}

// storedBy is when a row was stored, as far as the clock can be trusted: one
// stored while it was ahead is as old as the next one that wasn't.
func storedBy(ctx context.Context, tx *store.Tx, operator string, id int64, stored, now time.Time) (time.Time, error) {
	if !stored.After(now) {
		return stored, nil
	}
	var ms int64
	err := tx.QueryRowContext(ctx, storedQuery, operator, id, now.UnixMilli()).Scan(&ms)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return now, nil
	case err != nil:
		return time.Time{}, err
	}
	return fromMillis(ms), nil
}

// Row returns a row; ErrNoRow when the operator has none with that id.
func (l *Log) Row(ctx context.Context, operator string, id int64) (r Row, err error) {
	err = l.db.ReadTx(ctx, "applog.row", func(tx *store.Tx) error {
		r, err = loadRow(ctx, tx, operator, id)
		return err
	})
	if err != nil {
		return Row{}, fmt.Errorf("applog: %w", err)
	}
	return r, nil
}

// refQuery, deliveredQuery and answeredQuery repeat their indexes' conditions.
// A row that was deleted with its topic (chat 0) is nobody's home any more, but
// its delivery and its answer still happened.
// refQuery names its index, since the ORDER BY makes the primary key look good.
// Rows of other channels answer and ask nothing here: only what was said in the
// app is the app's to give, and an answer elsewhere is none in the app.
const (
	refQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_ref
		WHERE operator = ? AND ref = ? AND ref <> '' AND kind = 'message' AND via = '' AND chat <> 0 ORDER BY id LIMIT 1`
	// One that was deleted with its topic isn't stored again either.
	deliveredQuery = `SELECT EXISTS (SELECT 1 FROM app_messages WHERE operator = ?1 AND turn = ?2 AND turn <> '' AND n = ?3)
		OR EXISTS (SELECT 1 FROM app_dropped WHERE operator = ?1 AND turn = ?2 AND n = ?3)`
	answeredQuery = `SELECT EXISTS (SELECT 1 FROM app_messages WHERE operator = ? AND re = ? AND re <> '' AND turn <> ? AND via = '')`
)

// ByRef returns the row from the app that the Front knows as ref; ErrNoRow when
// there is none.
func (t *Tx) ByRef(ref string) (Row, error) {
	r, err := scanRow(t.tx.QueryRowContext(t.ctx, refQuery, t.operator, ref))
	return r, noRow(err)
}

// ByRef is Tx.ByRef outside a write.
func (l *Log) ByRef(ctx context.Context, operator, ref string) (r Row, err error) {
	err = l.db.ReadTx(ctx, "applog.ref", func(tx *store.Tx) error {
		r, err = scanRow(tx.QueryRowContext(ctx, refQuery, operator, ref))
		return noRow(err)
	})
	if err != nil {
		return Row{}, fmt.Errorf("applog: %w", err)
	}
	return r, nil
}

// Delivered says whether the delivery n of a turn has its rows, and whether
// another turn has already answered re.
func (t *Tx) Delivered(turn string, n int, re string) (here, elsewhere bool, err error) {
	if err := t.tx.QueryRowContext(t.ctx, deliveredQuery, t.operator, turn, n).Scan(&here); err != nil {
		return false, false, err
	}
	err = t.tx.QueryRowContext(t.ctx, answeredQuery, t.operator, re, turn).Scan(&elsewhere)
	return here, elsewhere, err
}

// Drop notes that the delivery n of a turn gets no rows, so that none are made
// later either, when what stood in its way is gone.
func (t *Tx) Drop(turn string, n int) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_dropped (operator, turn, n, at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		t.operator, turn, n, t.now.UnixMilli())
	return err
}

// Has says whether the operator has the chat, and it isn't deleted.
func (t *Tx) Has(chat int64) (bool, error) {
	_, err := loadChat(t.ctx, t.tx, t.operator, chat)
	if errors.Is(err, ErrNoChat) {
		return false, nil
	}
	return err == nil, err
}

const placesQuery = `SELECT chat, topic FROM app_messages INDEXED BY app_messages_re
	WHERE operator = ? AND re = ? AND re <> '' AND via = '' AND chat <> 0 GROUP BY chat, topic ORDER BY MIN(id)`

// Places returns the chats that show the answer to re: where it was said first,
// then its topic. None when it has no rows, or they were deleted.
func (l *Log) Places(ctx context.Context, operator, re string) ([]int64, error) {
	rows, err := l.db.Read().QueryContext(ctx, placesQuery, operator, re)
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var chat, topic int64
		if err := rows.Scan(&chat, &topic); err != nil {
			return nil, fmt.Errorf("applog: %w", err)
		}
		for _, c := range []int64{chat, topic} {
			if c != 0 && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out, rows.Err()
}

// Answered says whether the log has an answer to re.
func (l *Log) Answered(ctx context.Context, operator, re string) (yes bool, err error) {
	if err := l.db.Read().QueryRowContext(ctx, answeredQuery, operator, re, "").Scan(&yes); err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return yes, nil
}

func noRow(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoRow
	}
	return err
}
