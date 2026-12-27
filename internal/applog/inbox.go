package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// openRowQuery repeats the condition of app_messages_open, which SQLite can't
// use without it. storedQuery is when the next row was stored whose clock
// wasn't ahead.
const (
	openRowQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_open
		WHERE operator = ? AND state IN ('queued', 'taken') AND sender = 'operator' AND via = '' ORDER BY id LIMIT 1`
	storedQuery = `SELECT stored_at FROM app_messages WHERE operator = ? AND id > ? AND stored_at <= ? ORDER BY id LIMIT 1`
)

// Open returns the operator's oldest message from the app that is neither done
// nor failed, and how long ago it was stored; ErrNoRow when there is none. A
// row stored while the clock was ahead is as old as the next one that wasn't.
func (l *Log) Open(ctx context.Context, operator string) (r Row, age time.Duration, err error) {
	err = l.db.ReadTx(ctx, "applog.open", func(tx *store.Tx) error {
		if r, err = scanRow(tx.QueryRowContext(ctx, openRowQuery, operator)); err != nil {
			return noRow(err)
		}
		now := l.now()
		since := r.StoredAt
		if since.After(now) {
			since = now
			var ms int64
			err := tx.QueryRowContext(ctx, storedQuery, operator, r.ID, now.UnixMilli()).Scan(&ms)
			if err == nil {
				since = fromMillis(ms)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		age = now.Sub(since)
		return nil
	})
	if err != nil {
		return Row{}, 0, fmt.Errorf("applog: %w", err)
	}
	return r, age, nil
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
