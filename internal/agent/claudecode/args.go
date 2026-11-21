// Package claudecode drives headless Claude Code (`claude -p`) as an
// agent.Agent, speaking its documented stream-json protocol. What was
// learned empirically about that protocol is in docs/agent-protocol.md.
package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
)

// Environment variables Claude Code reads.
const (
	// EnvOAuthToken carries the long-lived subscription token from
	// `claude setup-token`.
	EnvOAuthToken = "CLAUDE_CODE_OAUTH_TOKEN" //nolint:gosec // the variable's name, not a credential
	// EnvMCPToolTimeout bounds one MCP tool call, in milliseconds. The relay's
	// ask_user blocks for the question wait window, so it must exceed that.
	EnvMCPToolTimeout = "MCP_TOOL_TIMEOUT"
	// EnvMCPTimeout bounds MCP server startup, in milliseconds.
	EnvMCPTimeout = "MCP_TIMEOUT"
	// EnvMCPIdleTimeout is the HTTP MCP idle timeout (ms; default five
	// minutes, reset only by progress). ask_user blocks silently for the
	// whole question window, so the factory disables it with 0.
	EnvMCPIdleTimeout = "CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT"
	// EnvMCPAutoBackground moves long MCP calls to background tasks (which
	// lose their result); 0 keeps them in the turn.
	EnvMCPAutoBackground = "CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS"
	// EnvPrintBGWaitCeiling bounds how long -p waits for background work
	// after the final turn (ms; default ten minutes).
	EnvPrintBGWaitCeiling = "CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS"
	// EnvDisableAutoupdater keeps a step from trying to update the CLI.
	EnvDisableAutoupdater = "DISABLE_AUTOUPDATER"
)

const (
	// DefaultBinary is the agent executable name.
	DefaultBinary = "claude"
	// DefaultPermissionMode is what agent steps run under: file edits are
	// auto-approved, everything else goes through allow rules or the
	// permission tool.
	DefaultPermissionMode = "acceptEdits"

	// maxArgPrompt is the largest prompt passed as an argument; Linux caps a
	// single argv string at 128 KiB, so longer prompts go in on stdin.
	maxArgPrompt = 96 * 1024
)

// Validation errors.
var (
	ErrNoSessionID = errors.New("claudecode: spec needs a SessionID")
	ErrNoPrompt    = errors.New("claudecode: spec needs a Prompt")
)

// Options tune how the driver invokes the binary.
type Options struct {
	// Binary is the executable; DefaultBinary when empty.
	Binary string
	// PermissionMode is passed as --permission-mode; DefaultPermissionMode when empty.
	PermissionMode string
	// SettingsFile, when set, is passed as --settings (host runs; in a
	// container the typer mounts it as ~/.claude/settings.json instead).
	SettingsFile string
}

// Invocation is the command line for one turn.
type Invocation struct {
	Argv []string
	// PromptOnStdin is set when the prompt is too long for an argument; the
	// caller must then feed spec.Prompt on stdin.
	PromptOnStdin bool
}

// Args builds the command line for one turn.
func Args(_ context.Context, opts *Options, spec *agent.Spec) (*Invocation, error) {
	if spec.SessionID == "" {
		return nil, ErrNoSessionID
	}

	if spec.Prompt == "" {
		return nil, ErrNoPrompt
	}

	binary := opts.Binary
	if binary == "" {
		binary = DefaultBinary
	}

	argv := []string{binary, "-p"}

	stdin := len(spec.Prompt) > maxArgPrompt
	if !stdin {
		argv = append(argv, spec.Prompt)
	}

	argv = append(argv, "--output-format", "stream-json", "--verbose")

	if spec.Resume {
		argv = append(argv, "--resume", spec.SessionID)
	} else {
		argv = append(argv, "--session-id", spec.SessionID)
	}

	argv = append(argv, leverArgs(spec)...)
	argv = append(argv, permissionArgs(opts, spec)...)

	mcp, err := mcpArgs(spec)
	if err != nil {
		return nil, err
	}

	argv = append(argv, mcp...)

	if opts.SettingsFile != "" {
		argv = append(argv, "--settings", opts.SettingsFile)
	}

	if spec.AppendSystemPrompt != "" {
		argv = append(argv, "--append-system-prompt", spec.AppendSystemPrompt)
	}

	return &Invocation{Argv: argv, PromptOnStdin: stdin}, nil
}

// Env renders spec.Env as sorted KEY=VALUE pairs.
func Env(_ context.Context, spec *agent.Spec) []string {
	env := make([]string, 0, len(spec.Env))
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}

	sort.Strings(env)

	return env
}

func leverArgs(spec *agent.Spec) []string {
	var argv []string

	if spec.Model != "" {
		argv = append(argv, "--model", spec.Model)
	}

	if spec.Effort != "" {
		argv = append(argv, "--effort", spec.Effort)
	}

	if spec.BudgetUSD > 0 {
		argv = append(argv, "--max-budget-usd", strconv.FormatFloat(spec.BudgetUSD, 'f', -1, 64))
	}

	if spec.MaxTurns > 0 {
		argv = append(argv, "--max-turns", strconv.Itoa(spec.MaxTurns))
	}

	if len(spec.JSONSchema) > 0 {
		argv = append(argv, "--json-schema", string(spec.JSONSchema))
	}

	return argv
}

func permissionArgs(opts *Options, spec *agent.Spec) []string {
	mode := opts.PermissionMode
	if mode == "" {
		mode = DefaultPermissionMode
	}

	argv := []string{"--permission-mode", mode}

	if spec.PermissionTool != "" {
		argv = append(argv, "--permission-prompts", "host", "--permission-prompt-tool", spec.PermissionTool)
	} else {
		argv = append(argv, "--permission-prompts", "none")
	}

	// Comma-joined single arguments: the flags are variadic and would
	// otherwise swallow whatever follows them.
	if len(spec.AllowedTools) > 0 {
		argv = append(argv, "--allowedTools", strings.Join(spec.AllowedTools, ","))
	}

	if len(spec.DisallowedTools) > 0 {
		argv = append(argv, "--disallowedTools", strings.Join(spec.DisallowedTools, ","))
	}

	return argv
}

// mcpConfig is the --mcp-config document shape.
type mcpConfig struct {
	Servers map[string]mcpServer `json:"mcpServers"`
}

type mcpServer struct {
	Headers map[string]string `json:"headers,omitempty"`
	Type    string            `json:"type"`
	URL     string            `json:"url"`
}

func mcpArgs(spec *agent.Spec) ([]string, error) {
	// Project and user MCP servers stay out of Typers unless a workflow asks
	// for them, so strict mode is on even with no servers of our own.
	if len(spec.MCP) == 0 {
		return []string{"--strict-mcp-config"}, nil
	}

	cfg := mcpConfig{Servers: make(map[string]mcpServer, len(spec.MCP))}
	for _, s := range spec.MCP {
		cfg.Servers[s.Name] = mcpServer{Type: "http", URL: s.URL, Headers: s.Headers}
	}

	doc, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("encoding mcp config: %w", err)
	}

	return []string{"--mcp-config", string(doc), "--strict-mcp-config"}, nil
}
