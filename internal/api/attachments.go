package api

import (
	"errors"
	"mime"
	"net/http"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// inline are the types a browser may show in the page; anything else is a
// download.
var inline = map[string]bool{"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true}

// attachment serves a file an operator sent. Its type is the stored one
// for images, otherwise a download, so nothing sent can run in the console.
func (d *Deps) attachment(w http.ResponseWriter, r *http.Request) {
	if d.Attachments == nil {
		writeProblem(w, r, apperr.New(apperr.CodeUnavailable, "attachments are off on this server"))
		return
	}
	a, f, err := d.Attachments.Open(r.PathValue("operator"), r.PathValue("id"))
	if errors.Is(err, attachment.ErrNotFound) {
		writeProblem(w, r, apperr.New(apperr.CodeNotFound, "no such attachment"))
		return
	}
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, max-age=3600")
	disposition := "attachment"
	if inline[a.MIME] {
		h.Set("Content-Type", a.MIME)
		disposition = "inline"
	} else {
		h.Set("Content-Type", "application/octet-stream")
	}
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": a.Name}))
	http.ServeContent(w, r, "", a.At, f)
}
