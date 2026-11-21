package typer_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

func TestContainerArgs(t *testing.T) {
	t.Parallel()

	c := &typer.Container{
		Image:  "localhost/example-dev:latest",
		Name:   "codetyper-r1-implement",
		Labels: []string{"codetyper.run=r1"},
		Env:    []string{"DISABLE_AUTOUPDATER=1"},
		Mounts: []typer.Mount{
			{Source: "/home/user/repos/example", Target: "/home/user/repos/example"},
			{Source: "/home/user/.config/agents/docs", Target: "/home/user/.config/agents/docs", ReadOnly: true},
			{Source: "codetyper_claude-home", Target: "/home/user/.claude"},
		},
	}

	argv, err := c.Args(t.Context(), "/home/user/repos/example/trees/x", []string{"claude", "-p", "hi"}, []string{"CLAUDE_CODE_OAUTH_TOKEN=t"})
	if err != nil {
		t.Fatalf("Args: %v", err)
	}

	joined := strings.Join(argv, " ")

	for _, want := range []string{
		"podman run --rm --interactive --userns=keep-id --network=host --security-opt unmask=/proc/*",
		"--name codetyper-r1-implement",
		"--label codetyper.run=r1",
		"--workdir /home/user/repos/example/trees/x",
		"--volume /home/user/repos/example:/home/user/repos/example ",
		"--volume /home/user/.config/agents/docs:/home/user/.config/agents/docs:ro",
		"--volume codetyper_claude-home:/home/user/.claude",
		"--env DISABLE_AUTOUPDATER ",
		"--env CLAUDE_CODE_OAUTH_TOKEN ",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv missing %q:\n%s", want, joined)
		}
	}

	tail := argv[len(argv)-4:]
	if !slices.Equal(tail, []string{"localhost/example-dev:latest", "claude", "-p", "hi"}) {
		t.Errorf("argv tail = %q", tail)
	}

	if slices.Contains(argv, "--tty") {
		t.Error("steps must not allocate a TTY")
	}

	if strings.Contains(joined, "OAUTH_TOKEN=t") || strings.Contains(joined, "AUTOUPDATER=1") {
		t.Errorf("environment values must not appear in argv:\n%s", joined)
	}
}

func TestAgentEnv(t *testing.T) {
	t.Parallel()

	env := typer.AgentEnv(t.Context(), "tok", 15*time.Minute)

	want := map[string]string{
		"CLAUDE_CODE_OAUTH_TOKEN":              "tok",
		"MCP_TOOL_TIMEOUT":                     "960000",
		"CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT":    "0",
		"CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS":   "0",
		"CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS": "60000",
		"DISABLE_AUTOUPDATER":                  "1",
	}

	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}

	if _, ok := typer.AgentEnv(t.Context(), "", time.Minute)["CLAUDE_CODE_OAUTH_TOKEN"]; ok {
		t.Error("empty token must not be exported")
	}
}

func TestContainerArgsNeedsImage(t *testing.T) {
	t.Parallel()

	c := &typer.Container{}
	if _, err := c.Args(t.Context(), "/x", []string{"true"}, nil); !errors.Is(err, typer.ErrNoImage) {
		t.Errorf("Args without image = %v", err)
	}
}

func TestContainerExecCommand(t *testing.T) {
	t.Parallel()

	c := &typer.Container{Image: "img"}

	cmd, err := c.Exec(t.Context(), "/w", []string{"true"}, nil)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}

	if cmd.Args[0] != "podman" || cmd.Cancel == nil || cmd.WaitDelay == 0 {
		t.Errorf("cmd = %+v", cmd)
	}

	withEnv, err := (&typer.Container{Image: "img", Env: []string{"A=1"}}).Exec(t.Context(), "/w", []string{"true"}, []string{"B=2"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}

	if !slices.Contains(withEnv.Env, "A=1") || !slices.Contains(withEnv.Env, "B=2") {
		t.Errorf("values must be in the podman process environment: %v", withEnv.Env[len(withEnv.Env)-3:])
	}
}
