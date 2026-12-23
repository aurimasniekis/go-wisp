package brain

import (
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Engine starts the model sessions that run brain turns.
type Engine interface {
	Start(ctx context.Context, spec StartSpec) (Conversation, error)
}

// StartSpec is what a session needs to start or resume.
type StartSpec struct {
	Thread string
	Model  string
	// Prompt is the brain's instructions, appended to Claude Code's own.
	Prompt string
	// Servers are the in-process MCP servers, by name.
	Servers map[string]*mcp.Server
	// Resume is a previous conversation's id; empty starts fresh.
	Resume string
	// Compacting is called before the conversation is compacted: the model
	// may not have all its earlier words after that. It returns before the
	// turn goes on.
	Compacting func()
	// Skills are SKILL.md documents by skill name, for the session's
	// working directory.
	Skills map[string]string
	// Deny are permission rules the session's tool calls may never match,
	// such as "mcp__orbit" for a server it is not given.
	Deny []string
}

// Conversation is one running model session. Turns do not overlap.
type Conversation interface {
	// Turn calls ended, unless it is nil, with each tool call as its result
	// arrives, one at a time and before it returns. The calls without a result
	// are only in the TurnResult, as Unfinished.
	Turn(ctx context.Context, text string, ended func(ToolCall)) (TurnResult, error)
	Close() error
}

// Afresher is a Conversation that can say it was begun afresh: the one it was
// to resume (StartSpec.Resume) is gone.
type Afresher interface {
	Afresh() bool
}

// ToolCall is one tool use in a turn.
type ToolCall struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input,omitempty"`
	Output  string          `json:"output,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
	// At is when the model asked for the call, DurationMS how long its
	// result took to come back (as the stream showed them).
	At         time.Time `json:"at,omitzero"`
	DurationMS float64   `json:"duration_ms,omitempty"`
	// Unfinished says the turn ended before the call did.
	Unfinished bool `json:"unfinished,omitempty"`
}

// TurnResult is what a turn did.
type TurnResult struct {
	SessionID  string     `json:"session_id"`
	Model      string     `json:"model,omitempty"`
	Text       string     `json:"text,omitempty"`
	Thinking   []string   `json:"-"`
	Tools      []ToolCall `json:"-"`
	Input      int64      `json:"input_tokens"`
	Output     int64      `json:"output_tokens"`
	CacheRead  int64      `json:"cache_read_tokens"`
	CacheWrite int64      `json:"cache_write_tokens"`
	CostUSD    float64    `json:"cost_usd"`
	// Duration is the turn's time, Start how long starting or resuming the
	// process took when this turn started it.
	Duration time.Duration `json:"duration"`
	Start    time.Duration `json:"start,omitempty"`
	// Steps is the model's tool-use steps in the turn.
	Steps int `json:"steps,omitempty"`
	// MCP lists the MCP servers that did not connect, as "name: status",
	// and MCP configuration the model's process refused.
	MCP []string `json:"mcp,omitempty"`
}
