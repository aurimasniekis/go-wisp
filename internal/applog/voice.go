package applog

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// unheardQuery repeats the condition of app_messages_open.
const unheardQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_open
	WHERE operator = ? AND state IN ('queued', 'taken') AND sender = 'operator' AND transcript = 'pending'
	ORDER BY id LIMIT ?`

// Unheard returns the operator's voice messages that wait for their transcript,
// the oldest first, at most limit of them.
func (l *Log) Unheard(ctx context.Context, operator string, limit int) (rows []Row, err error) {
	err = l.db.ReadTx(ctx, "applog.unheard", func(tx *store.Tx) error {
		rows, err = queryRows(ctx, tx, unheardQuery, operator, limit)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return rows, nil
}

// HasDelivery says whether the delivery n of a turn has its rows, so that
// nothing has to be made for it again. Tx.Delivered decides when it is stored.
func (l *Log) HasDelivery(ctx context.Context, operator, turn string, n int) (yes bool, err error) {
	if err := l.db.Read().QueryRowContext(ctx, deliveredQuery, operator, turn, n).Scan(&yes); err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return yes, nil
}

// AnsweredElsewhere says whether a turn other than turn has answered re: a
// delivery of turn would then be dropped. Tx.Delivered decides when it is
// stored.
func (l *Log) AnsweredElsewhere(ctx context.Context, operator, re, turn string) (yes bool, err error) {
	if err := l.db.Read().QueryRowContext(ctx, answeredQuery, operator, re, turn).Scan(&yes); err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return yes, nil
}
