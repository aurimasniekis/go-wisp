package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// mcpFor moves the brain settings' mcp list onto the servers: each server
// it names gets "brain" in its for list, and the list leaves the settings.
func mcpFor(ctx context.Context, tx *sql.Tx) error {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT doc FROM resources WHERE kind = 'settings' AND id = 'brain'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return fmt.Errorf("brain settings: %w", err)
	}
	list, ok := doc["mcp"]
	if !ok {
		return nil
	}
	var names []string
	if err := json.Unmarshal(list, &names); err != nil {
		return fmt.Errorf("brain settings: mcp: %w", err)
	}
	now := time.Now().UnixMicro()
	update := func(kind, id string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE resources SET doc = ?, revision = revision + 1, updated_at = ?, updated_by = 'migration'
			WHERE kind = ? AND id = ?`, string(b), now, kind, id)
		return err
	}
	for _, name := range names {
		var sraw string
		err := tx.QueryRowContext(ctx, `SELECT doc FROM resources WHERE kind = 'mcp_server' AND id = ?`, name).Scan(&sraw)
		if errors.Is(err, sql.ErrNoRows) {
			continue // the setup check refused this already
		}
		if err != nil {
			return err
		}
		var srv map[string]any
		if err := json.Unmarshal([]byte(sraw), &srv); err != nil {
			return fmt.Errorf("mcp server %s: %w", name, err)
		}
		var who []any
		if f, ok := srv["for"].([]any); ok {
			who = f
		}
		if slices.Contains(who, any("brain")) {
			continue
		}
		srv["for"] = append(who, "brain")
		if err := update("mcp_server", name, srv); err != nil {
			return err
		}
	}
	delete(doc, "mcp")
	return update("settings", "brain", doc)
}
