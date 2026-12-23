package live

import (
	"context"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Missed are the ids of user's messages that a gateway let go before it had
// found their account (telegram.ignored) within the last day, and that they
// were not told of (telegram.missed).
func (m *Manager) Missed(ctx context.Context, user int64) ([]int64, error) {
	if m.cfg.Flush != nil {
		m.cfg.Flush()
	}
	first := trace.NewID(time.Now().Add(-expiredAge))
	rows, err := m.cfg.DB.Read().QueryContext(ctx, `SELECT DISTINCT json_extract(i.data, '$.message') FROM items i
		WHERE i.type = 'telegram.ignored' AND i.id >= ? AND json_extract(i.data, '$.user') = ?
		AND json_extract(i.data, '$.message') IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM items d WHERE d.type = 'telegram.missed' AND d.id >= ?
			AND json_extract(d.data, '$.user') = json_extract(i.data, '$.user')
			AND json_extract(d.data, '$.message') = json_extract(i.data, '$.message'))`, first, user, first)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
