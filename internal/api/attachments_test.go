package api_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

func TestAttachments(t *testing.T) {
	t.Parallel()
	store := attachment.New(t.TempDir())
	c := newServerWith(t, func(d *api.Deps) { d.Attachments = store })
	img, err := store.Save(attachment.Attachment{Operator: "me", Kind: "photo", MIME: "image/png"}, strings.NewReader("png"))
	if err != nil {
		t.Fatal(err)
	}
	page, err := store.Save(attachment.Attachment{Operator: "me", Kind: "document", Name: "x.html", MIME: "text/html"}, strings.NewReader("<script>"))
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *http.Response {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, c.srv.URL+api.Prefix+path, nil)
		req.Header.Set("Authorization", "Bearer "+c.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	res := get("/attachments/me/" + img.ID)
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/png" || string(body) != "png" ||
		!strings.HasPrefix(res.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("image: %d %v %q", res.StatusCode, res.Header, body)
	}
	// Anything but an image is a download, never a page.
	res = get("/attachments/me/" + page.ID)
	if res.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") ||
		!strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("html: %v", res.Header)
	}
	if res := get("/attachments/me/f-nope"); res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown: %d", res.StatusCode)
	}
}
