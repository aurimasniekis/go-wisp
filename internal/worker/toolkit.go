package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/mcpbridge"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EventReport is a worker reporting through its toolkit: a result, a
// question or progress (Event.Report).
const EventReport = "report"

// Report kinds.
const (
	ReportResult   = "result"   // the job's result: the session tells the operator
	ReportQuestion = "question" // a fact only the operator knows
	ReportProgress = "progress" // a word on a long job
)

// MaxReportFiles is the most files one report may name.
const MaxReportFiles = 10

// Report is what a worker sent back with its toolkit.
type Report struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	// Files are paths in the worker's folder (Info.Dir), checked to be
	// regular files inside it.
	Files []string `json:"files,omitempty"`
}

// toolkitName is a worker's toolkit server name: "wisp-" and a random
// part. Until claude/hooks tells an MCP session which worker opened it
// (go-x task tsk_01m9wmsmtbe1pa20657ysmcgv9), the name is what ties the
// server to its worker, so it can't be guessed by another worker.
func toolkitName() string {
	const alphabet = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "wisp-" + string(b)
}

// serveToolkit serves worker id's toolkit under name on the hooks socket.
func (m *Manager) serveToolkit(id, name string) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "wisp", Version: "v1"}, nil)
	report := func(kind string) func(context.Context, *mcp.CallToolRequest, reportIn) (*mcp.CallToolResult, any, error) {
		return func(_ context.Context, _ *mcp.CallToolRequest, in reportIn) (*mcp.CallToolResult, any, error) {
			if err := m.report(id, Report{Kind: kind, Text: in.Text, Files: in.Files}); err != nil {
				return nil, nil, err
			}
			msg := map[string]string{
				ReportResult:   "Sent to the brain. End your turn now; a follow-up, if any, comes as your next message.",
				ReportQuestion: "Asked. End your turn now; the answer comes as your next message.",
				ReportProgress: "Noted. Carry on.",
			}[kind]
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, nil, nil
		}
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "report_result", Description: "Send the job's result to the brain, once, when the job is done or can't be done. text: the full result in plain words, whole (what was asked for, with where it came from, names and quotes in their original language). files: up to 10 files in your folder to send to the operator (images, documents, charts), as paths relative to your folder."}, report(ReportResult))
	mcp.AddTool(srv, &mcp.Tool{Name: "ask", Description: "Ask the operator, through the brain, a fact only they know: one short question. Then end your turn; the answer comes as your next message. Never ask for permission for what the job needs."}, report(ReportQuestion))
	mcp.AddTool(srv, &mcp.Tool{Name: "report_progress", Description: "On a long job (over 10 minutes), say in a sentence how it goes. Not for the result."}, report(ReportProgress))
	m.hooks.OnMCP(name, mcpbridge.New(srv))
}

type reportIn struct {
	Text  string   `json:"text" jsonschema:"plain words"`
	Files []string `json:"files,omitempty" jsonschema:"paths of files in your folder, relative to it (report_result only)"`
}

// report checks a worker's report and emits it.
func (m *Manager) report(id string, r Report) error {
	r.Text = strings.TrimSpace(r.Text)
	if r.Text == "" {
		return errors.New("say something: text is empty")
	}
	if len(r.Files) > 0 && r.Kind != ReportResult {
		return errors.New("only report_result sends files")
	}
	if len(r.Files) > MaxReportFiles {
		return fmt.Errorf("%d files: the most is %d", len(r.Files), MaxReportFiles)
	}
	m.mu.Lock()
	j := m.workers[id]
	var dir string
	if j != nil {
		dir = j.info.Dir
	}
	m.mu.Unlock()
	if j == nil || dir == "" {
		return errors.New("this worker has ended")
	}
	for i, f := range r.Files {
		rel, err := fileIn(dir, f)
		if err != nil {
			return err
		}
		r.Files[i] = rel
	}
	m.mu.Lock()
	snap := j.snapshot()
	m.mu.Unlock()
	m.emit(Event{Kind: EventReport, Worker: snap, Report: &r})
	return nil
}

// fileIn returns path (relative to dir, or absolute inside it) as a clean
// path relative to dir, refusing anything outside it or not a file.
func fileIn(dir, path string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errors.New("your folder is gone")
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("%s: no such file", path)
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside your folder: save it in your folder first", path)
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", path)
	}
	return rel, nil
}

// toolkitServer is the MCP configuration of a worker's toolkit: the hook
// binary relays it to the toolkit served on the hooks socket.
func (m *Manager) toolkitServer(name string) settings.MCPServer {
	args := append(append([]string{}, m.cfg.Hook[1:]...), "hook", "mcp", name)
	return settings.MCPServer{Type: settings.TransportStdio, Command: m.cfg.Hook[0], Args: args}
}

// guide is the worker's CLAUDE.md: its role and how to report, with the
// toolkit's server name.
func guide(name string) string {
	return strings.ReplaceAll(guideText, "{{server}}", name)
}

const guideText = `# You are a worker

You work for a personal assistant's brain, which works for one person, the operator. Your job is the first message you get: do it completely, on your own, in this folder. The brain reads what you report and passes it on. The operator may watch this terminal, but only the brain types to you.

## Reporting: the {{server}} tools

- When the job is done, call report_result once. text is the full result in plain words: what the job asked for, whole (the menu, the findings, what you changed and how you checked it), with where it came from. Keep names, quotes and menus in their original language. files lists files in this folder to send to the operator (images, documents, charts): save anything they should get here first, then name it. Then end your turn.
- If the job can't be done, report_result what failed and what you tried.
- A fact only the operator knows: ask, with one short question, then end your turn: the answer comes as your next message. Don't ask in plain text, and don't ask for permission for what the job needs.
- On a long job (over 10 minutes), report_progress now and then, in a sentence.
- After report_result the brain may send a follow-up as your next message, or stop you.

## Working

- Files the operator sent are in attachments/.
- Use the web, the shell and the tools you have as the job needs. Prefer a source's own pages, in its own language.
- Stay in this folder: change nothing outside it unless the job says so.
`
