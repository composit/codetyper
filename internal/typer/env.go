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

// printBGWaitCeiling bounds the wait for background work after a turn; a
// step is over when its result is in.
const printBGWaitCeiling = time.Minute

// AgentEnv is the environment every agent step gets: the subscription token
// (if any), MCP timeouts that let ask_user block for the whole question
// window (the tool timeout above it, the five-minute HTTP idle timeout off,
// no backgrounding of long calls), a short wait for background work after
// the final turn, and no self-updating.
func AgentEnv(_ context.Context, token string, questionWait time.Duration) map[string]string {
	env := map[string]string{
		claudecode.EnvMCPToolTimeout:     strconv.FormatInt((questionWait + mcpTimeoutMargin).Milliseconds(), 10),
		claudecode.EnvMCPIdleTimeout:     "0",
		claudecode.EnvMCPAutoBackground:  "0",
		claudecode.EnvPrintBGWaitCeiling: strconv.FormatInt(printBGWaitCeiling.Milliseconds(), 10),
		claudecode.EnvDisableAutoupdater: "1",
	}

	if token != "" {
		env[claudecode.EnvOAuthToken] = token
	}

	return env
}
