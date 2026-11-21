// Package agent defines how the factory drives a coding agent for one
// headless turn, independently of which agent it is. Implementations live in
// subpackages (claudecode, fake); the typer supplies the Exec that decides
// whether the agent process runs on the host or inside a step container.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"time"
)

// Errors shared by implementations.
var (
	// ErrNoResult means the process ended without reporting a result; the
	// turn's outcome is unknown and the step should be treated as failed.
	ErrNoResult = errors.New("agent: process ended without a result")
)

// Agent executes one headless turn and returns when the process ends. A
// follow-up (an answer to a question, a retry after a failed verify) is
// another Run with the same SessionID and Resume set.
type Agent interface {
	Run(ctx context.Context, spec *Spec, run Exec, events chan<- Event) (*Turn, error)
}

// Exec wraps the agent command for execution. argv[0] is the agent binary as
// it must be invoked where it runs; env are KEY=VALUE pairs the agent needs;
// dir is the working directory as the agent should see it. The host Exec runs
// argv directly; the typer's Exec prefixes a podman invocation and passes env
// through --env. Implementations set Cancel and WaitDelay so that canceling
// ctx interrupts the agent gracefully and still lets it write its result.
type Exec func(ctx context.Context, dir string, argv, env []string) (*exec.Cmd, error)

// Spec is everything one turn needs.
type Spec struct {
	// Env is extra environment for the agent process (auth token, timeouts).
	Env map[string]string
	// WorkDir is the working directory as the agent should see it.
	WorkDir string
	// Prompt is the user turn.
	Prompt string
	// AppendSystemPrompt is added to the agent's default system prompt.
	AppendSystemPrompt string
	// SessionID identifies the conversation; required (a UUID).
	SessionID string
	// Model and Effort are the resolved levers for this step.
	Model  string
	Effort string
	// PermissionTool names the MCP tool that answers permission prompts
	// (e.g. mcp__codetyper__permission). Empty means prompts are denied.
	PermissionTool string
	// JSONSchema, when set, makes the agent return structured output
	// conforming to it.
	JSONSchema json.RawMessage
	// MCP lists the MCP servers the agent may use; nothing else is loaded.
	MCP []MCPServer
	// DisallowedTools and AllowedTools are Claude Code permission rules
	// (e.g. "AskUserQuestion", "Bash(just *)").
	DisallowedTools []string
	AllowedTools    []string
	// BudgetUSD caps API spend for this turn; MaxTurns caps agentic turns.
	BudgetUSD float64
	MaxTurns  int
	// Resume continues the SessionID conversation instead of starting it.
	Resume bool
}

// MCPServer is an HTTP MCP server the agent connects to.
type MCPServer struct {
	Headers map[string]string
	Name    string
	URL     string
}

// Event is one observable thing the agent process did: a protocol line on
// stdout, a chunk of stderr, or its exit. The runner stores every event.
type Event struct {
	Time    time.Time
	Kind    EventKind
	Payload string
}

// EventKind classifies an Event.
type EventKind string

// Event kinds.
const (
	// EventStream is one line of the agent's streaming protocol (JSON).
	EventStream EventKind = "stream"
	// EventStderr is a line of the agent's stderr.
	EventStderr EventKind = "stderr"
	// EventExit is the process exit; the payload is the exit code.
	EventExit EventKind = "exit"
	// EventStdout is a line of a command step's stdout.
	EventStdout EventKind = "stdout"
)

// Turn is what one headless turn reported.
type Turn struct {
	ModelUsage       map[string]ModelUsage `json:"model_usage,omitempty"`
	SessionID        string                `json:"session_id"`
	Subtype          string                `json:"subtype"`
	StopReason       string                `json:"stop_reason,omitempty"`
	TerminalReason   string                `json:"terminal_reason,omitempty"`
	ResultText       string                `json:"result,omitempty"`
	StructuredOutput json.RawMessage       `json:"structured_output,omitempty"`
	Raw              json.RawMessage       `json:"raw,omitempty"`
	Denials          []PermissionDenial    `json:"permission_denials,omitempty"`
	Usage            Usage                 `json:"usage"`
	CostUSD          float64               `json:"cost_usd"`
	DurationMS       int64                 `json:"duration_ms"`
	DurationAPIMS    int64                 `json:"duration_api_ms"`
	NumTurns         int                   `json:"num_turns"`
	ExitCode         int                   `json:"exit_code"`
	IsError          bool                  `json:"is_error"`
}

// Usage is the token usage of a turn.
type Usage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
}

// ModelUsage is the usage and cost attributed to one model within a turn.
type ModelUsage struct {
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// PermissionDenial records a tool call the agent was not allowed to make.
type PermissionDenial struct {
	ToolName  string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	ToolInput json.RawMessage `json:"tool_input,omitempty"`
}

// Succeeded reports whether the turn completed normally.
func (t *Turn) Succeeded() bool {
	return !t.IsError && t.Subtype == "success"
}
