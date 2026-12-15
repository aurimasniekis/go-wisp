package api

import (
	"cmp"
	"context"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// inline are the types a browser may show in the page; anything else is a
// download.
var inline = map[string]bool{"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true}

// attachment serves a file an operator sent. Its type is the stored one
// for images, otherwise a download, so nothing sent can run in the console.
func (d *Deps) attachment(w http.ResponseWriter, r *http.Request) {
	if d.Attachments == nil {
		writeProblem(w, r, errNoAttachments)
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

// MaxMessageFiles is the most files one message carries.
const MaxMessageFiles = 10

// Attachment is a stored file.
type Attachment = attachment.Attachment

func registerAttachments(a huma.API, d *Deps) {
	tag := "Attachments"
	type uploadIn struct {
		Operator string `path:"operator"`
		Source   string `query:"source" enum:"web_chat,api,playground" default:"web_chat" doc:"Where it will be sent"`
		RawBody  huma.MultipartFormFiles[struct {
			File huma.FormFile `form:"file" required:"true" doc:"The file"`
		}]
	}
	o := op("upload-attachment", http.MethodPost, "/attachments/{operator}",
		"Keep a file to send in a chat or playground message (up to 20 MiB); name it in the message's files", tag)
	o.MaxBodyBytes = attachment.MaxSize + 1<<20
	o.DefaultStatus = http.StatusCreated
	huma.Register(a, o, func(ctx context.Context, in *uploadIn) (*body[Attachment], error) {
		if d.Attachments == nil {
			return nil, fail(errNoAttachments)
		}
		sd, err := setup.Load(ctx, d.DB)
		if err != nil {
			return nil, fail(err)
		}
		if !slices.ContainsFunc(sd.Operators, func(o persona.Operator) bool { return o.ID == in.Operator }) {
			return nil, fail(errNotYours("operator", in.Operator))
		}
		f := in.RawBody.Data().File
		defer f.Close()
		if f.Size > attachment.MaxSize {
			return nil, fail(apperr.New(apperr.CodeInvalid, "the file is %s: the most is %s", attachment.HumanSize(f.Size), attachment.HumanSize(attachment.MaxSize)))
		}
		at, err := d.Attachments.Upload(attachment.Attachment{Operator: in.Operator, Name: f.Filename, MIME: f.ContentType,
			Source: cmp.Or(in.Source, "web_chat")}, f)
		if errors.Is(err, attachment.ErrTooLarge) {
			return nil, fail(apperr.New(apperr.CodeInvalid, "the file is over %s", attachment.HumanSize(attachment.MaxSize)))
		}
		if err != nil {
			return nil, fail(err)
		}
		return &body[Attachment]{at}, nil
	})
}

var errNoAttachments = apperr.New(apperr.CodeUnavailable, "attachments are off on this server")

// messageFiles looks up the files a message names, and returns the text the
// Front gets: the message's text, then a line naming each file.
func (d *Deps) messageFiles(operator, text string, ids []string) (string, []Attachment, error) {
	text = strings.TrimSpace(text)
	if len(ids) == 0 {
		if text == "" {
			return "", nil, apperr.New(apperr.CodeInvalid, "empty message")
		}
		return text, nil, nil
	}
	if d.Attachments == nil {
		return "", nil, errNoAttachments
	}
	if len(ids) > MaxMessageFiles {
		return "", nil, apperr.New(apperr.CodeInvalid, "%d files: send at most %d in one message", len(ids), MaxMessageFiles)
	}
	lines := []string{}
	if text != "" {
		lines = append(lines, text)
	}
	var files []Attachment
	for _, id := range ids {
		a, err := d.Attachments.Get(operator, id)
		if err != nil {
			return "", nil, apperr.New(apperr.CodeInvalid, "no file %q: upload it first", id)
		}
		if slices.ContainsFunc(files, func(f Attachment) bool { return f.ID == a.ID }) {
			continue
		}
		files = append(files, a)
		lines = append(lines, a.Line())
	}
	return strings.Join(lines, "\n"), files, nil
}
