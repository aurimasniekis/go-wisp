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
