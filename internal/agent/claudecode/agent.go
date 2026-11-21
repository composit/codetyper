package claudecode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
)

// Agent drives one headless Claude Code turn per Run.
type Agent struct {
	opts Options
}

// New returns an Agent with opts.
func New(opts Options) *Agent {
	return &Agent{opts: opts}
}

// Run starts the agent through run, forwards every stdout line and stderr
// line to events, and returns the Turn from the result line. The process's
// exit code is recorded on the Turn; a process that exits without a result
// yields ErrNoResult.
//
// Output goes through io.Pipes rather than StdoutPipe so that exec's
// WaitDelay also bounds how long a grandchild that inherited the pipes (a
// stray shell started by the agent) can keep the turn from finishing.
func (a *Agent) Run(ctx context.Context, spec *agent.Spec, run agent.Exec, events chan<- agent.Event) (*agent.Turn, error) {
	inv, err := Args(ctx, &a.opts, spec)
	if err != nil {
		return nil, err
	}

	cmd, err := run(ctx, spec.WorkDir, inv.Argv, Env(ctx, spec))
	if err != nil {
		return nil, fmt.Errorf("preparing agent command: %w", err)
	}

	if inv.PromptOnStdin {
		cmd.Stdin = strings.NewReader(spec.Prompt)
	}

	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	cmd.Stdout = outW
	cmd.Stderr = errW

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting agent: %w", err)
	}

	slog.DebugContext(ctx, "agent started", "pid", cmd.Process.Pid, "session_id", spec.SessionID, "resume", spec.Resume)

	var (
		wg       sync.WaitGroup
		turn     *agent.Turn
		parseErr error
	)

	wg.Go(func() { agent.StreamLines(ctx, errR, agent.EventStderr, events, nil) })
	wg.Go(func() { turn, parseErr = readStream(ctx, outR, events) })

	exitCode, waitErr := wait(cmd)

	// Wait has returned: the process is gone and exec has stopped copying,
	// so closing our ends releases the readers.
	_ = outW.Close() //nolint:errcheck // io.PipeWriter.Close never returns an error
	_ = errW.Close() //nolint:errcheck // io.PipeWriter.Close never returns an error

	wg.Wait()
	agent.SendEvent(ctx, events, agent.EventExit, strconv.Itoa(exitCode))

	if parseErr != nil {
		return nil, parseErr
	}

	if turn == nil {
		if cause := errors.Join(waitErr, ctx.Err()); cause != nil {
			return nil, fmt.Errorf("%w (exit %d): %w", agent.ErrNoResult, exitCode, cause)
		}

		return nil, fmt.Errorf("%w (exit %d)", agent.ErrNoResult, exitCode)
	}

	if waitErr != nil {
		slog.WarnContext(ctx, "agent exited untidily but reported a result", "error", waitErr)
	}

	turn.ExitCode = exitCode

	return turn, nil
}

// readStream forwards stdout lines as events and parses the result line.
func readStream(ctx context.Context, r io.Reader, events chan<- agent.Event) (*agent.Turn, error) {
	var (
		turn     *agent.Turn
		parseErr error
	)

	agent.StreamLines(ctx, r, agent.EventStream, events, func(line []byte) {
		kind := Classify(ctx, line)

		if kind.Type == TypeSystem && kind.Subtype == "init" {
			if bad := UnconnectedServers(ctx, line); len(bad) > 0 {
				slog.WarnContext(ctx, "mcp servers not connected", "servers", bad)
				agent.SendEvent(ctx, events, agent.EventStderr, "codetyper: mcp servers not connected: "+strings.Join(bad, "; "))
			}

			return
		}

		if kind.Type != TypeResult {
			return
		}

		t, err := ParseResult(ctx, line)
		if err != nil {
			parseErr = err

			return
		}

		turn = t
	})

	return turn, parseErr
}

// wait reaps the process and returns its exit code; -1 when unknown. A
// canceled context makes Wait report ctx.Err() even for a clean exit, so
// the code is read from ProcessState rather than inferred from the error.
func wait(cmd *exec.Cmd) (int, error) {
	err := cmd.Wait()

	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}

	if err == nil {
		return code, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) || errors.Is(err, exec.ErrWaitDelay) {
		return code, nil
	}

	return code, fmt.Errorf("waiting for agent: %w", err)
}
