// Package typer runs steps where they belong: inside a per-step podman
// container with exactly the mounts that step needs. It also owns the repo
// lifecycle (bare clone plus one worktree per run).
package typer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Errors.
var (
	ErrNoImage = errors.New("typer: container image not set")
)

const (
	// containerWaitDelay is how long an interrupted container gets to finish
	// (Claude Code writes its result on SIGINT) before the client is killed.
	containerWaitDelay = 60 * time.Second
	podmanBinary       = "podman"
)

// Mount is a bind mount or named volume. A Source without a leading slash
// is a named volume.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}

// Container describes one step's container. Exec satisfies agent.Exec.
type Container struct {
	// Image is the project's dev image, e.g. localhost/example-dev:latest.
	Image string
	// Name is the container name; also carried as a label for cleanup.
	Name string
	// Labels are podman labels (key=value).
	Labels []string
	// Env is extra environment baked into every command.
	Env []string
	// Mounts are the bind mounts and volumes for this step.
	Mounts []Mount
}

// Args returns the podman argv that runs argv inside the container with dir
// as the working directory. The flags mirror the `_run` recipe in
// ~/repos/common.just, minus the TTY and the ssh-agent:
//
//   - --userns=keep-id so files the agent writes are owned by the host user;
//   - --network=host so the agent reaches the factory's MCP relay on loopback;
//   - --security-opt unmask=/proc/* so Claude Code's bubblewrap sandbox can
//     mount a fresh procfs inside the container.
//
// Environment variables are passed by name only (`--env KEY`); podman copies
// the value from its own environment, which Exec sets. Values therefore never
// appear in the process table, which other users on the host can read.
func (c *Container) Args(_ context.Context, dir string, argv, env []string) ([]string, error) {
	if c.Image == "" {
		return nil, ErrNoImage
	}

	out := []string{
		podmanBinary, "run", "--rm", "--interactive",
		"--userns=keep-id", "--network=host", "--security-opt", "unmask=/proc/*",
	}

	if c.Name != "" {
		out = append(out, "--name", c.Name)
	}

	for _, l := range c.Labels {
		out = append(out, "--label", l)
	}

	if dir != "" {
		out = append(out, "--workdir", dir)
	}

	for _, m := range c.Mounts {
		spec := m.Source + ":" + m.Target
		if m.ReadOnly {
			spec += ":ro"
		}

		out = append(out, "--volume", spec)
	}

	for _, e := range c.Env {
		out = append(out, "--env", envName(e))
	}

	for _, e := range env {
		out = append(out, "--env", envName(e))
	}

	out = append(out, c.Image)
	out = append(out, argv...)

	return out, nil
}

// Exec builds the podman command. Canceling ctx sends SIGINT to the podman
// client, which proxies it to the container's main process.
func (c *Container) Exec(ctx context.Context, dir string, argv, env []string) (*exec.Cmd, error) {
	podman, err := c.Args(ctx, dir, argv, env)
	if err != nil {
		return nil, err
	}

	processEnv := append(os.Environ(), c.Env...)
	processEnv = append(processEnv, env...)

	cmd := exec.CommandContext(ctx, podman[0], podman[1:]...) //nolint:gosec // argv is built from the step definition
	cmd.Env = processEnv
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return fmt.Errorf("interrupting container: %w", err)
		}

		return nil
	}
	cmd.WaitDelay = containerWaitDelay

	return cmd, nil
}

func envName(kv string) string {
	name, _, _ := strings.Cut(kv, "=")

	return name
}

// Remove force-removes the container if it is still around, for cleanup
// after a killed client left it running.
func (c *Container) Remove(ctx context.Context) error {
	if c.Name == "" {
		return nil
	}

	cmd := exec.CommandContext(ctx, podmanBinary, "rm", "--force", "--ignore", c.Name) //nolint:gosec // the name is ours
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("removing container %s: %w: %s", c.Name, err, out)
	}

	return nil
}
