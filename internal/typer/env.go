package typer

import (
	"context"
	"strconv"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
)

// mcpTimeoutMargin is added to the question wait window so Claude Code does
// not cut an ask_user call short while the relay is still waiting.
const mcpTimeoutMargin = time.Minute

// AgentEnv is the environment every agent step gets: the subscription token
// (if any), an MCP tool timeout that outlasts the question wait window, and
// no self-updating.
func AgentEnv(_ context.Context, token string, questionWait time.Duration) map[string]string {
	env := map[string]string{
		claudecode.EnvMCPToolTimeout:     strconv.FormatInt((questionWait + mcpTimeoutMargin).Milliseconds(), 10),
		claudecode.EnvDisableAutoupdater: "1",
	}

	if token != "" {
		env[claudecode.EnvOAuthToken] = token
	}

	return env
}
