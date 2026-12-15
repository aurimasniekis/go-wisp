package brain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// Attachments are the operator's files: the ones they sent, and the ones
// sessions keep to send them (internal/attachment); *attachment.Store
// implements it.
type Attachments interface {
	Path(operator, id string) (attachment.Attachment, string, error)
	Upload(a attachment.Attachment, r io.Reader) (attachment.Attachment, error)
}

// maxNoteFiles is the most files one note carries.
const maxNoteFiles = 10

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
		"an image you can look at, or a text file's text. Files you keep with share_file are here too. Other files (PDFs, audio, video) are described: give them to a worker (start_worker attachments) to work with."},
		func(_ context.Context, _ *mcp.CallToolRequest, in attachmentIn) (*mcp.CallToolResult, any, error) {
			content, err := t.attachment(in.ID)
			if err != nil {
				return nil, nil, err
			}
			return &mcp.CallToolResult{Content: content}, nil, nil
		})
	if s.cfg.Workers != nil {
		add(srv, "share_file", "Keep a file from one of your workers' folders (a chart, a report, a fixed file) to send to the operator: it returns an id for note's files.", t.share)
	}
}

type shareIn struct {
	Worker string `json:"worker" jsonschema:"the worker (w-...) whose folder has the file"`
	Path   string `json:"path" jsonschema:"the file's path in the worker's folder, such as out/chart.png"`
}

// share keeps a file from one of the session's workers' folders, to send
// to the operator with a note.
func (t *tools) share(_ context.Context, in shareIn) (any, error) {
	_, info, err := t.mine("share_file", in.Worker)
	if err != nil {
		return nil, err
	}
	path, err := inside(info.Dir, in.Path)
	if err != nil {
		return nil, t.refuse("share_file", err)
	}
	f, err := os.Open(path) //nolint:gosec // checked to be in the worker's folder
	if err != nil {
		return nil, t.refuse("share_file", fmt.Errorf("%s: no such file in the worker's folder", in.Path))
	}
	defer f.Close()
	st, err := f.Stat()
	switch {
	case err != nil:
		return nil, t.refuse("share_file", err)
	case !st.Mode().IsRegular():
		return nil, t.refuse("share_file", fmt.Errorf("%s is not a file", in.Path))
	case st.Size() > attachment.MaxSize:
		return nil, t.refuse("share_file", fmt.Errorf("%s is %s: the most is %s", in.Path, attachment.HumanSize(st.Size()), attachment.HumanSize(attachment.MaxSize)))
	}
	a, err := t.s.cfg.Attachments.Upload(attachment.Attachment{Operator: t.s.cfg.Operator, Name: filepath.Base(path), Source: "worker", Message: info.ID}, f)
	if err != nil {
		return nil, t.refuse("share_file", err)
	}
	return fmt.Sprintf("Kept as %s: %s, %s, %s. Send it with note's files; the attachment tool shows it.", a.ID, a.Name, a.Kind, attachment.HumanSize(a.Size)), nil
}

// inside resolves rel in dir, links followed, refusing anything outside it.
func inside(dir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q: give a path inside the worker's folder", rel)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errors.New("the worker's folder is gone")
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, filepath.Clean(rel)))
	if err != nil {
		return "", fmt.Errorf("%s: no such file in the worker's folder", rel)
	}
	if r, err := filepath.Rel(root, path); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the worker's folder", rel)
	}
	return path, nil
}

// noteFiles resolves the files a note sends.
func (t *tools) noteFiles(kind string, ids []string) ([]attachment.Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	switch {
	case t.s.cfg.Attachments == nil:
		return nil, errors.New("files are not available here")
	case kind == front.NoteHold:
		return nil, errors.New("a hold note isn't delivered now: send files with tell or call")
	case len(ids) > maxNoteFiles:
		return nil, fmt.Errorf("%d files: send at most %d with one note", len(ids), maxNoteFiles)
	}
	var out []attachment.Attachment
	for _, id := range ids {
		a, _, err := t.s.cfg.Attachments.Path(t.s.cfg.Operator, id)
		if err != nil {
			return nil, fmt.Errorf("no file %q: keep a worker's file with share_file first", id)
		}
		if !slices.ContainsFunc(out, func(b attachment.Attachment) bool { return b.ID == a.ID }) {
			out = append(out, a)
		}
	}
	return out, nil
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
