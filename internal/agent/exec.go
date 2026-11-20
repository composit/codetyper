package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// ErrEmptyArgv is returned when an Exec is given nothing to run.
var ErrEmptyArgv = errors.New("agent: empty argv")

// hostWaitDelay is how long a canceled host process gets to finish its
// result after SIGINT before it is killed.
const hostWaitDelay = 30 * time.Second

// HostExec runs the agent directly on this machine, inheriting the current
// environment plus env. Canceling ctx sends SIGINT so Claude Code ends the
// turn and writes its result; SIGKILL follows after hostWaitDelay.
func HostExec(ctx context.Context, dir string, argv, env []string) (*exec.Cmd, error) {
	if len(argv) == 0 {
		return nil, ErrEmptyArgv
	}

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // running the agent is the point
	cmd.Dir = dir

	cmd.Env = append(os.Environ(), env...)

	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return fmt.Errorf("interrupting agent: %w", err)
		}

		return nil
	}
	cmd.WaitDelay = hostWaitDelay

	return cmd, nil
}
