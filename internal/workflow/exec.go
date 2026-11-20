package workflow

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

// Executor decides where a step's processes run. Containers runs each step
// in its own podman container with the step's mount sets; Host runs them
// directly, for tests and for development on the workstation.
type Executor interface {
	// Exec returns the agent.Exec for one step attempt. env is extra
	// environment from the mount sets (e.g. GIT_SSH_COMMAND).
	Exec(ctx context.Context, run *store.Run, step *Step, attempt int) (agent.Exec, []string, error)
}

// Host runs steps on this machine.
type Host struct{}

// Exec returns HostExec; mount sets are meaningless on the host.
func (Host) Exec(context.Context, *store.Run, *Step, int) (agent.Exec, []string, error) {
	return agent.HostExec, nil, nil
}

// Containers runs each step in a podman container built from the project's
// dev image.
type Containers struct {
	Mounter *typer.Mounter
	// Image names the image for a repository; typer.DevImage when nil.
	Image func(repo string) string
}

// Exec resolves the step's mount sets into a container for this attempt.
func (c *Containers) Exec(ctx context.Context, run *store.Run, step *Step, attempt int) (agent.Exec, []string, error) {
	sets, err := step.MountSets(ctx)
	if err != nil {
		return nil, nil, err
	}

	res, err := c.Mounter.Resolve(ctx, sets, run.Repo)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving mounts for step %s: %w", step.Name, err)
	}

	image := typer.DevImage(run.Repo)
	if c.Image != nil {
		image = c.Image(run.Repo)
	}

	if err := typer.CheckImage(ctx, image, run.Repo); err != nil {
		return nil, nil, fmt.Errorf("step %s: %w", step.Name, err)
	}

	container := &typer.Container{
		Image:  image,
		Name:   containerName(run.ID, step.Name, attempt),
		Labels: []string{"codetyper.run=" + run.ID, "codetyper.step=" + step.Name},
		Mounts: res.Mounts,
	}

	return container.Exec, res.Env, nil
}

func containerName(runID, step string, attempt int) string {
	short := runID
	if len(short) > shortIDLen {
		short = short[:shortIDLen]
	}

	return fmt.Sprintf("codetyper-%s-%s-%d", short, strings.ReplaceAll(step, "_", "-"), attempt)
}

// shellArgv wraps a rendered command for bash with the usual strict flags.
func shellArgv(script string) []string {
	return []string{"bash", "-euo", "pipefail", "-c", script}
}

// prepareCommand builds the process for a command step through run.
func prepareCommand(ctx context.Context, run agent.Exec, dir, script string, env []string) (*exec.Cmd, error) {
	cmd, err := run(ctx, dir, shellArgv(script), env)
	if err != nil {
		return nil, fmt.Errorf("preparing command: %w", err)
	}

	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}

	return cmd, nil
}
