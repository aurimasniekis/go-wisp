package brain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// Attachments are the files the operator sent (internal/attachment);
// *attachment.Store implements it.
type Attachments interface {
	Path(operator, id string) (attachment.Attachment, string, error)
}

// The most the attachment tool returns: images as images, text as text.
const (
	maxImage = 5 << 20
	maxText  = 200 << 10
)

// readableImages are the image types the model reads.
var readableImages = map[string]bool{"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true}

// addFileTools registers the attachment tool on a session's server.
func (s *Supervisor) addFileTools(srv *mcp.Server, t *tools) {
	mcp.AddTool(srv, &mcp.Tool{Name: "attachment", Description: "A file the operator sent, by its id (f-…, from a message's [photo f-…: name] line): " +
		"an image you can look at, or a text file's text. Other files (PDFs, audio, video) are described: give them to a worker (start_worker attachments) to work with."},
		func(_ context.Context, _ *mcp.CallToolRequest, in attachmentIn) (*mcp.CallToolResult, any, error) {
			content, err := t.attachment(in.ID)
			if err != nil {
				return nil, nil, err
			}
			return &mcp.CallToolResult{Content: content}, nil, nil
		})
}

type attachmentIn struct {
	ID string `json:"id" jsonschema:"the attachment id, f-..."`
}

func (t *tools) attachment(id string) ([]mcp.Content, error) {
	a, path, err := t.s.cfg.Attachments.Path(t.s.cfg.Operator, id)
	if err != nil {
		return nil, t.refuse("attachment", fmt.Errorf("no attachment %q", id))
	}
	about := fmt.Sprintf("%s %q, %s, %s, sent %s", a.Kind, a.Name, a.MIME, attachment.HumanSize(a.Size), a.At.In(t.s.cfg.Location).Format("2006-01-02 15:04"))
	text := func(s string) []mcp.Content { return []mcp.Content{&mcp.TextContent{Text: s}} }
	readable := readableImages[a.MIME] && a.Size <= maxImage || textual(a.MIME) && a.Size <= maxText
	if !readable {
		return text(about + ". It can't be shown here: give it to a worker (start_worker with attachments) to open it."), nil
	}
	b, err := readAll(path, max(maxImage, maxText))
	if err != nil {
		return nil, t.refuse("attachment", err)
	}
	if readableImages[a.MIME] {
		return []mcp.Content{&mcp.TextContent{Text: about}, &mcp.ImageContent{Data: b, MIMEType: a.MIME}}, nil
	}
	if !utf8.Valid(b) {
		return text(about + ". It is not UTF-8 text: give it to a worker to open it."), nil
	}
	return text(about + ":\n\n" + string(b)), nil
}

// textual says whether a MIME type is text the model reads as it is.
func textual(m string) bool {
	m, _, _ = strings.Cut(m, ";")
	switch {
	case strings.HasPrefix(m, "text/"):
		return true
	case m == "application/json", m == "application/xml", m == "application/yaml", m == "application/x-yaml", m == "application/toml":
		return true
	}
	return false
}

func readAll(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // the store's own file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

// attachmentFiles resolves ids for a worker.
func (t *tools) attachmentFiles(ids []string) ([]worker.File, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if t.s.cfg.Attachments == nil {
		return nil, errors.New("attachments are not available here")
	}
	var out []worker.File
	seen := map[string]bool{}
	for _, id := range ids {
		a, path, err := t.s.cfg.Attachments.Path(t.s.cfg.Operator, id)
		if err != nil {
			return nil, fmt.Errorf("no attachment %q", id)
		}
		name := a.Name
		if seen[name] {
			name = a.ID + "-" + name
		}
		seen[name] = true
		out = append(out, worker.File{Name: name, Path: path})
	}
	return out, nil
}
