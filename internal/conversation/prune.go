package conversation

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// pruneBatch is how many conversations one Prune deletes at most.
const pruneBatch = 200

// Pruned is what one Prune deleted.
type Pruned struct {
	Conversations int
	Items         int
	// Threads are the threads left with no item at all, whose workers'
	// recordings and directories can go too.
	Threads []string
}

// Prune deletes conversations that ended before cutoff, with their items,
// except those with feedback (kept for review). It deletes at most a batch;
// call it again while it returns a full one.
func Prune(ctx context.Context, db *store.DB, cutoff time.Time) (Pruned, error) {
	var out Pruned
	err := db.Tx(ctx, "conversation.prune", func(tx *store.Tx) error {
		found, err := strs(ctx, tx, `SELECT id FROM conversations c WHERE ended_at IS NOT NULL AND ended_at < ?
			AND NOT EXISTS (SELECT 1 FROM feedback f WHERE f.conversation_id = c.id) ORDER BY ended_at LIMIT ?`, cutoff.UnixMicro(), pruneBatch)
		if err != nil {
			return err
		}
		ids := make([]any, len(found))
		for i, id := range found {
			ids[i] = id
		}
		if len(ids) == 0 {
			return nil
		}
		in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
		threads, err := strs(ctx, tx, `SELECT DISTINCT thread FROM items WHERE thread <> '' AND conversation IN `+in, ids...)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM items WHERE conversation IN `+in, ids...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		out.Items = int(n)
		if res, err = tx.ExecContext(ctx, `DELETE FROM conversations WHERE id IN `+in, ids...); err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		out.Conversations = int(n)
		for _, th := range threads {
			var left int
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM items WHERE thread = ?)`, th).Scan(&left); err != nil {
				return err
			}
			if left == 0 {
				out.Threads = append(out.Threads, th)
			}
		}
		return nil
	})
	if err != nil {
		return Pruned{}, fmt.Errorf("conversation: prune: %w", err)
	}
	return out, nil
}

// Full reports whether p deleted a whole batch, so more may be due.
func (p Pruned) Full() bool { return p.Conversations >= pruneBatch }

func strs(ctx context.Context, tx *store.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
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
