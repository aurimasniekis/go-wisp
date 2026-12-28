package signin

import (
	"context"
	"time"

	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// tokenStore is the store of the API tokens. A token that a signed-in user
// issues or revokes is written in one transaction with the check that they
// may (accounts.MayChange); a write without one goes straight through.
type tokenStore struct {
	sqlstore.TokenStore[webapi.TokenScope]
	db *store.DB
}

// Insert implements token.Store.
func (s tokenStore) Insert(ctx context.Context, r token.Record[webapi.TokenScope], digest []byte) error {
	if _, ok := webapi.ChangeCheckFrom(ctx); !ok {
		return s.TokenStore.Insert(ctx, r, digest)
	}
	return s.db.Tx(ctx, "tokens.insert", func(tx *store.Tx) error {
		if err := accounts.MayChange(ctx, tx, r.OwnerID); err != nil {
			return err
		}
		return s.InsertTx(ctx, tx, r, digest)
	})
}

// Revoke implements token.Store.
func (s tokenStore) Revoke(ctx context.Context, id string, at time.Time) error {
	if _, ok := webapi.ChangeCheckFrom(ctx); !ok {
		return s.TokenStore.Revoke(ctx, id, at)
	}
	return s.db.Tx(ctx, "tokens.revoke", func(tx *store.Tx) error {
		r, err := s.GetTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := accounts.MayChange(ctx, tx, r.OwnerID); err != nil {
			return err
		}
		return s.RevokeTx(ctx, tx, id, at)
	})
}
