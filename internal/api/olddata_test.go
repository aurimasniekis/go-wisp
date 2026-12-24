package api_test

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

func TestOperatorOldData(t *testing.T) {
	t.Parallel()
	files := attachment.New(filepath.Join(t.TempDir(), "attachments"))
	c := newServerWith(t, func(d *api.Deps) { d.Attachments = files })
	ctx := t.Context()
	kinds := func(id string) []any {
		t.Helper()
		st, _, body := c.do("GET", "/config/operator/"+id+"/old-data", nil)
		if st != http.StatusOK {
			t.Fatalf("%s: %d %v", id, st, body)
		}
		return body["items"].([]any)
	}
	if got := kinds("old"); len(got) != 0 {
		t.Errorf("an id never used: %v", got)
	}
	// What a removed operator leaves behind.
	acc, err := c.sign.Accounts.Create(ctx, "ada", "Ada", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"old", "me"} {
		if err := c.sign.Accounts.SetAccess(ctx, acc.ID, "operator", []string{id}); err != nil {
			t.Fatal(err)
		}
		if _, err := files.Save(attachment.Attachment{ID: "f-1", Operator: id, Kind: "document", Name: "a.txt"}, strings.NewReader("a")); err != nil {
			t.Fatal(err)
		}
		if id == "old" {
			if got := kinds("old"); !slices.Equal(got, []any{"account links", "attachments"}) {
				t.Errorf("an old id: %v", got)
			}
		}
	}
	if got := kinds("me"); len(got) != 0 {
		t.Errorf("an operator there is: %v", got)
	}
	if got := kinds("%2e%2e"); len(got) != 0 {
		t.Errorf("not an id: %v", got)
	}
}

// An operator's account doesn't see what is kept under an id: the check is configuration.
func TestOldDataNeedsConfiguration(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	acc, err := c.sign.Accounts.Create(ctx, "olive", "Olive", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, acc.ID, "operator", []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, acc.ID, "olive", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	o := *c
	o.token = tok
	for _, id := range []string{"old", "me"} {
		if st, _, body := o.do("GET", "/config/operator/"+id+"/old-data", nil); st != http.StatusForbidden || body["code"] != "forbidden" {
			t.Errorf("%s: %d %v, want 403 forbidden", id, st, body)
		}
	}
}
