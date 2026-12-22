package live

import (
	"context"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// How far back a gateway's waiting message is still asked for again
// (expiredAge) and looked at at all (waitingAge).
const (
	expiredAge = 24 * time.Hour
	waitingAge = 7 * 24 * time.Hour
)

// Waiting are the messages a gateway recorded as received (gateway.inbox)
// that it is not done with and no Front took (operator.message: from there on
// they are resume's), oldest first. One is Stale once it is older than what
// resume answers, or was given maxTries times.
func (m *Manager) Waiting(ctx context.Context, operator string) ([]front.Waiting, error) {
	now := time.Now()
	rows, err := m.cfg.DB.Read().QueryContext(ctx, `SELECT json_extract(i.data, '$.message'),
		COALESCE(json_extract(i.data, '$.kind'), ''), COALESCE(json_extract(i.data, '$.user'), 0), min(i.ts), count(*),
		COALESCE((SELECT json_extract(f.data, '$.attachment') FROM items f WHERE f.trace = i.trace AND f.type = 'telegram.file'
			AND json_extract(f.data, '$.message') = json_extract(i.data, '$.message') LIMIT 1), '')
		FROM items i
		WHERE i.trace = ? AND i.type = 'gateway.inbox' AND i.ts >= ? AND json_extract(i.data, '$.done') IS NULL
		AND json_extract(i.data, '$.message') IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM items d WHERE d.trace = i.trace AND d.type = 'gateway.inbox' AND d.ts >= i.ts
			AND json_extract(d.data, '$.done') AND json_extract(d.data, '$.message') = json_extract(i.data, '$.message'))
		AND NOT EXISTS (SELECT 1 FROM items b WHERE b.trace = i.trace AND b.type = 'operator.message' AND b.ts >= i.ts
			AND json_extract(b.data, '$.id') = json_extract(i.data, '$.message'))
		GROUP BY json_extract(i.data, '$.message') ORDER BY min(i.id)`, operator, now.Add(-waitingAge).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []front.Waiting
	for rows.Next() {
		var w front.Waiting
		var first int64
		var tries int
		if err := rows.Scan(&w.Message, &w.Kind, &w.User, &first, &tries, &w.Attachment); err != nil {
			return nil, err
		}
		age := now.Sub(time.UnixMilli(first))
		w.Stale, w.Expired = age > resumeWindow || tries >= maxTries, age > expiredAge
		out = append(out, w)
	}
	return out, rows.Err()
}
