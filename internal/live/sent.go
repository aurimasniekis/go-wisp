package live

import (
	"context"
	"database/sql"
	"errors"
)

// SentNote is the brain's note that the message a gateway sent to the operator
// from account carried (telegram.note); empty when none is recorded.
func (m *Manager) SentNote(ctx context.Context, operator string, account int64, message string) (string, error) {
	var note string
	// +trace keeps the search on the index by type: these items are few, the
	// operator's history is long.
	err := m.cfg.DB.Read().QueryRowContext(ctx, `SELECT COALESCE(json_extract(data, '$.note'), '') FROM items
		WHERE type = 'telegram.note' AND +trace = ? AND json_extract(data, '$.account') = ? AND json_extract(data, '$.message') = ?
		ORDER BY id DESC LIMIT 1`, operator, account, message).Scan(&note)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return note, err
}
