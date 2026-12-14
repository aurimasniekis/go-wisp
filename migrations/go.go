package migrations

import (
	"context"
	"database/sql"

	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/sqlkeystore"
	"github.com/aurimasniekis/go-x/sqlmigrate"
)

// Go returns the migrations written in Go: the tables of go-x modules,
// created by their own schemas so that they match the module's code.
func Go() []sqlmigrate.Migration {
	return []sqlmigrate.Migration{
		{Version: 20261215000000001, Name: "changefeed", Func: run(changefeed.Schema)},
		{Version: 20261215000000002, Name: "keyring", Func: run(sqlkeystore.Schema)},
		{Version: 20261217000000001, Name: "auth", Func: run(sqlstore.Schema)},
	}
}

func run(schema string) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, schema)
		return err
	}
}
