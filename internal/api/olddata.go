package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// operatorID is what an id that was an operator's can look like; it is one
// name in a path.
var operatorID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// registerOldData registers the check for what an operator's id already has.
// Nothing of it goes away when the operator is removed from the setup
// (docs/console.md, "Accounts and sign-in").
func registerOldData(a huma.API, d *Deps) {
	huma.Register(a, op("operator-old-data", http.MethodGet, "/config/operator/{id}/old-data",
		"What is already kept under an id that no operator has: an operator added under it gets all of it back", "Configuration"),
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*body[list[string]], error) {
			kinds, err := d.oldData(ctx, in.ID)
			return &body[list[string]]{list[string]{Items: kinds}}, fail(err)
		})
}

// oldData names the kinds of data kept under id, none when an operator has it.
func (d *Deps) oldData(ctx context.Context, id string) ([]string, error) {
	out := []string{}
	if !operatorID.MatchString(id) {
		return out, nil
	}
	var there bool
	if err := d.DB.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM resources WHERE kind = ? AND id = ?)`,
		setup.KindOperator, id).Scan(&there); err != nil || there {
		return out, err
	}
	scope, err := memory.Scope(id)
	if err != nil {
		return out, nil //nolint:nilerr // no memory was ever kept under such an id
	}
	for _, c := range []struct{ kind, query, arg string }{
		{"account links", `SELECT EXISTS (SELECT 1 FROM account_operators WHERE operator = ?)`, id},
		{"conversations", `SELECT EXISTS (SELECT 1 FROM conversations WHERE operator = ?)`, id},
		{"brain sessions", `SELECT EXISTS (SELECT 1 FROM brain_sessions WHERE operator = ?)`, id},
		{"memory", `SELECT EXISTS (SELECT 1 FROM memory_heads WHERE scope = ?)`, scope.String()},
		{"iOS app history", `SELECT EXISTS (SELECT 1 FROM app_messages WHERE operator = ?)`, id},
	} {
		var found bool
		if err := d.DB.Read().QueryRowContext(ctx, c.query, c.arg).Scan(&found); err != nil {
			return nil, err
		}
		if found {
			out = append(out, c.kind)
		}
	}
	if d.Attachments != nil {
		files, err := os.ReadDir(filepath.Join(d.Attachments.Dir, id))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if len(files) > 0 {
			out = append(out, "attachments")
		}
	}
	return out, nil
}
