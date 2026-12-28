package setup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// appSourcesKey is the meta key that says the setup has had its chance to get
// the iOS app's sources: they were added, or it was stored by a wisp that knew
// them. Without the key an administrator who deletes them would get them back.
const appSourcesKey = "setup.ios_sources"

func markAppSources(ctx context.Context) func(*store.Tx) error {
	return func(tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value, updated_at) VALUES (?, '1', ?) ON CONFLICT (key) DO NOTHING`,
			appSourcesKey, tx.Now().UnixMicro())
		return err
	}
}

// AddAppSources gives a setup stored before the iOS app's sources existed the
// built-in ones, once (docs/ios-app.md, "Sources"), and reports whether it
// did. A source that has one of their ids stays as it is.
func AddAppSources(ctx context.Context, st Stores) (bool, error) {
	if _, err := Info(ctx, st.DB); errors.Is(err, ErrNotSeeded) {
		return false, nil // the seed brings them
	} else if err != nil {
		return false, err
	}
	var v string
	err := st.DB.Read().QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, appSourcesKey).Scan(&v)
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var writes []config.Write
	for _, w := range Writes(Default()) {
		if w.Kind != KindSource || w.ID != front.SourceApp && w.ID != front.SourceAppVoice {
			continue
		}
		_, err := st.Config.Get(ctx, w.Kind, w.ID)
		if err == nil {
			continue
		}
		if !errors.Is(err, apperr.ErrNotFound) {
			return false, err
		}
		w.Create = true
		writes = append(writes, w)
	}
	if _, err := st.Config.ApplyWith(ctx, "setup", markAppSources(ctx), writes...); err != nil {
		return false, fmt.Errorf("setup: add the iOS app's sources: %w", err)
	}
	return len(writes) > 0, nil
}

// HasApp says whether the stored setup has the iOS app's source.
func HasApp(ctx context.Context, q config.Querier) (bool, error) {
	return IsApp(ctx, q, front.SourceApp)
}

// IsApp says whether the stored setup has a source with this id on the iOS
// app's channel.
func IsApp(ctx context.Context, q config.Querier, source string) (bool, error) {
	r, err := config.Get(ctx, q, KindSource, source)
	if errors.Is(err, apperr.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s front.Source
	if err := json.Unmarshal(r.Doc, &s); err != nil {
		return false, fmt.Errorf("setup: source %s: %w", r.ID, err)
	}
	return s.Channel == front.ChannelApp, nil
}
