package migrations

import (
	"context"
	"database/sql"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

// Go returns the migrations written in Go: the tables of go-x modules
// (goxschema.go) and changes to stored documents. They have no checksum:
// never change one that was released.
func Go() []sqlmigrate.Migration {
	return []sqlmigrate.Migration{
		{Version: 20261215000000001, Name: "changefeed", Func: run(changefeed010)},
		{Version: 20261215000000002, Name: "keyring", Func: run(keyring010)},
		{Version: 20261217000000001, Name: "auth", Func: run(auth010)},
		{Version: 20261222000000001, Name: "mcp_for", Func: mcpFor},
		{Version: 20261231000000014, Name: "go_x_data", Func: goXData},
		// Empty until wisp serve, which has the key, converts the old log
		// (internal/auditlog). An older wisp refuses the database from here on.
		{Version: 20270101000000015, Name: "audit", Func: run(audit050)},
	}
}

func run(schema string) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, schema)
		return err
	}
}
