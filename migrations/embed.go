// Package migrations embeds Wisp's forward-only SQL schema migrations.
package migrations

import (
	"embed"
	"io/fs"
)

//go:embed main/*.sql
var mainFS embed.FS

// Main returns the migrations for the server's database.
func Main() fs.FS {
	sub, err := fs.Sub(mainFS, "main")
	if err != nil {
		panic(err) // the directory is embedded at build time
	}
	return sub
}
