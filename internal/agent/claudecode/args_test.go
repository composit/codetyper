package claudecode_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
)

func baseSpec() *agent.Spec {
	return &agent.Spec{
		SessionID: "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b",
		Prompt:    "reply with one word",
		WorkDir:   "/work",
	}
}

func flagValue(argv []string, flag string) (string, bool) {
	i := slices.Index(argv, flag)
	if i < 0 || i+1 >= len(argv) {
		return "", false
	}

	return argv[i+1], true
}

func TestArgsMinimal(t *testing.T) {
	t.Parallel()

	inv, err := claudecode.Args(t.Context(), &claudecode.Options{}, baseSpec())
	if err != nil {
		t.Fatalf("Args: %v", err)
	}

	if inv.PromptOnStdin {
		t.Error("short prompt should be an argument, not stdin")
	}

	argv := inv.Argv

	want := []string{"claude", "-p", "reply with one word", "--output-format", "stream-json", "--verbose", "--session-id", "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"}
	if !slices.Equal(argv[:len(want)], want) {
		t.Errorf("argv prefix = %q, want %q", argv[:len(want)], want)
	}

	if mode, _ := flagValue(argv, "--permission-mode"); mode != "acceptEdits" {
		t.Errorf("permission mode = %q", mode)
	}

	if prompts, _ := flagValue(argv, "--permission-prompts"); prompts != "none" {
		t.Errorf("permission prompts = %q, want none without a tool", prompts)
	}

	if !slices.Contains(argv, "--strict-mcp-config") {
		t.Error("strict mcp config should always be set")
	}

	if slices.Contains(argv, "--mcp-config") || slices.Contains(argv, "--model") || slices.Contains(argv, "--settings") {
		t.Errorf("unexpected optional flags in %q", argv)
	}
}

func TestArgsFull(t *testing.T) {
	t.Parallel()

	spec := baseSpec()
	spec.Resume = true
	spec.Model = "opus"
	spec.Effort = "high"
	spec.BudgetUSD = 2.5
	spec.MaxTurns = 40
	spec.JSONSchema = json.RawMessage(`{"type":"object"}`)
	spec.PermissionTool = "mcp__codetyper__permission"
	spec.AllowedTools = []string{"Bash(just *)", "Bash(go *)"}
	spec.DisallowedTools = []string{"AskUserQuestion"}
	spec.AppendSystemPrompt = "You run unattended."
	spec.MCP = []agent.MCPServer{{Name: "codetyper", URL: "http://127.0.0.1:7777/mcp", Headers: map[string]string{"Authorization": "Bearer t"}}}

	opts := &claudecode.Options{Binary: "/usr/local/bin/claude", PermissionMode: "auto", SettingsFile: "/s.json"}

	inv, err := claudecode.Args(t.Context(), opts, spec)
	if err != nil {
		t.Fatalf("Args: %v", err)
	}

	argv := inv.Argv
	if argv[0] != "/usr/local/bin/claude" {
		t.Errorf("binary = %q", argv[0])
	}

	checks := map[string]string{
		"--resume":                 spec.SessionID,
		"--model":                  "opus",
		"--effort":                 "high",
		"--max-budget-usd":         "2.5",
		"--max-turns":              "40",
		"--json-schema":            `{"type":"object"}`,
		"--permission-mode":        "auto",
		"--permission-prompts":     "host",
		"--permission-prompt-tool": "mcp__codetyper__permission",
		"--allowedTools":           "Bash(just *),Bash(go *)",
		"--disallowedTools":        "AskUserQuestion",
		"--settings":               "/s.json",
		"--append-system-prompt":   "You run unattended.",
	}

	for flag, want := range checks {
		if got, ok := flagValue(argv, flag); !ok || got != want {
			t.Errorf("%s = %q (present %v), want %q", flag, got, ok, want)
		}
	}

	if slices.Contains(argv, "--session-id") {
		t.Error("resume must not also pass --session-id")
	}
}

func TestArgsMCPConfig(t *testing.T) {
	t.Parallel()

	spec := baseSpec()
	spec.MCP = []agent.MCPServer{{Name: "codetyper", URL: "http://127.0.0.1:7777/mcp", Headers: map[string]string{"Authorization": "Bearer t"}}}

	inv, err := claudecode.Args(t.Context(), &claudecode.Options{}, spec)
	if err != nil {
		t.Fatalf("Args: %v", err)
	}

	argv := inv.Argv
	mcp, _ := flagValue(argv, "--mcp-config")

	var cfg struct {
		Servers map[string]struct {
			Headers map[string]string `json:"headers"`
			Type    string            `json:"type"`
			URL     string            `json:"url"`
		} `json:"mcpServers"`
	}

	if err := json.Unmarshal([]byte(mcp), &cfg); err != nil {
		t.Fatalf("mcp config not json: %v: %s", err, mcp)
	}

	srv := cfg.Servers["codetyper"]
	if srv.Type != "http" || srv.URL != "http://127.0.0.1:7777/mcp" || srv.Headers["Authorization"] != "Bearer t" {
		t.Errorf("mcp server = %+v", srv)
	}

	strict := slices.Index(argv, "--strict-mcp-config")
	if cfgIdx := slices.Index(argv, "--mcp-config"); strict < cfgIdx {
		t.Error("--strict-mcp-config should follow --mcp-config")
	}
}

func TestArgsLongPromptGoesToStdin(t *testing.T) {
	t.Parallel()

	spec := baseSpec()
	spec.Prompt = strings.Repeat("x", 200*1024)

	inv, err := claudecode.Args(t.Context(), &claudecode.Options{}, spec)
	if err != nil {
		t.Fatalf("Args: %v", err)
	}

	if !inv.PromptOnStdin {
		t.Error("long prompt should go to stdin")
	}

	if slices.Contains(inv.Argv, spec.Prompt) {
		t.Error("long prompt must not be in argv")
	}

	if inv.Argv[1] != "-p" || inv.Argv[2] != "--output-format" {
		t.Errorf("argv = %q", inv.Argv[:3])
	}
}

func TestArgsValidation(t *testing.T) {
	t.Parallel()

	noSession := baseSpec()
	noSession.SessionID = ""

	if _, err := claudecode.Args(t.Context(), &claudecode.Options{}, noSession); !errors.Is(err, claudecode.ErrNoSessionID) {
		t.Errorf("Args without session = %v", err)
	}

	noPrompt := baseSpec()
	noPrompt.Prompt = ""

	if _, err := claudecode.Args(t.Context(), &claudecode.Options{}, noPrompt); !errors.Is(err, claudecode.ErrNoPrompt) {
		t.Errorf("Args without prompt = %v", err)
	}
}

func TestEnvSorted(t *testing.T) {
	t.Parallel()

	spec := baseSpec()
	spec.Env = map[string]string{"MCP_TOOL_TIMEOUT": "900000", "CLAUDE_CODE_OAUTH_TOKEN": "x"}

	got := claudecode.Env(t.Context(), spec)
	want := []string{"CLAUDE_CODE_OAUTH_TOKEN=x", "MCP_TOOL_TIMEOUT=900000"}

	if !slices.Equal(got, want) {
		t.Errorf("Env = %q, want %q", got, want)
	}
}
