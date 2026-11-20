package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// ErrCommandFailed is wrapped into a failed command step's error.
var ErrCommandFailed = errors.New("command exited non-zero")

// commandOutput is a command step's stored output.
type commandOutput struct {
	Output   string `json:"output"`
	Command  string `json:"command"`
	ExitCode int    `json:"exit_code"`
}

// runCommand renders and runs a command step in the run's worktree, keeping
// its output as events and the tail as the step's output.
func (r *Runner) runCommand(ctx context.Context, run *store.Run, step *Step, rec *store.Step, data *Data) error {
	script, err := Render(ctx, step.Name, step.Run, data)
	if err != nil {
		return err
	}

	rec.InputJSON = jsonValue(map[string]any{"command": script, "timeout": step.CommandTimeout().String()})

	execFn, env, err := r.Exec.Exec(ctx, run, step, rec.Attempt)
	if err != nil {
		return fmt.Errorf("preparing executor: %w", err)
	}

	env = append(env, StepEnv(ctx, data)...)

	ctx, cancel := context.WithTimeout(ctx, step.CommandTimeout())
	defer cancel()

	cmd, err := prepareCommand(ctx, execFn, run.Worktree, script, env)
	if err != nil {
		return err
	}

	events := make(chan agent.Event, eventBuffer)
	done := make(chan struct{})

	go func() {
		defer close(done)

		r.record(ctx, run.ID, rec.ID, events)
	}()

	res, runErr := runWithOutput(ctx, cmd, events)

	close(events)
	<-done

	rec.OutputJSON = jsonValue(commandOutput{Command: script, ExitCode: res.exitCode, Output: res.tail})

	if runErr != nil {
		return runErr
	}

	if res.exitCode != 0 {
		return fmt.Errorf("%w (%d): %s", ErrCommandFailed, res.exitCode, truncateOutput(res.tail, failureTail))
	}

	return nil
}

// cmdResult is what a finished command left behind.
type cmdResult struct {
	tail     string
	exitCode int
}

// runWithOutput runs cmd, streams stdout and stderr as events, and returns
// the combined output tail and the exit code.
func runWithOutput(ctx context.Context, cmd *exec.Cmd, events chan<- agent.Event) (cmdResult, error) {
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	cmd.Stdout = outW
	cmd.Stderr = errW

	var (
		tail tailBuffer
		wg   sync.WaitGroup
	)

	if err := cmd.Start(); err != nil {
		return cmdResult{exitCode: -1}, fmt.Errorf("starting command: %w", err)
	}

	wg.Go(func() { agent.StreamLines(ctx, outR, agent.EventStdout, events, tail.add) })
	wg.Go(func() { agent.StreamLines(ctx, errR, agent.EventStderr, events, tail.add) })

	err := cmd.Wait()

	_ = outW.Close() //nolint:errcheck // io.PipeWriter.Close never returns an error
	_ = errW.Close() //nolint:errcheck // io.PipeWriter.Close never returns an error

	wg.Wait()

	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}

	agent.SendEvent(ctx, events, agent.EventExit, strconv.Itoa(exitCode))

	res := cmdResult{tail: tail.String(), exitCode: exitCode}

	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) && !errors.Is(err, exec.ErrWaitDelay) {
			if ctx.Err() != nil {
				return res, fmt.Errorf("command stopped: %w", ctx.Err())
			}

			return res, fmt.Errorf("waiting for command: %w", err)
		}
	}

	if ctx.Err() != nil && exitCode != 0 {
		return res, fmt.Errorf("%w: %w", ErrCommandFailed, ctx.Err())
	}

	return res, nil
}

// tailBuffer keeps the last outputTail bytes of lines fed to it.
type tailBuffer struct {
	buf strings.Builder
	mu  sync.Mutex
}

// String returns the retained tail.
func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return truncateOutput(t.buf.String(), outputTail)
}

func (t *tailBuffer) add(line []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.buf.Write(line)
	t.buf.WriteByte('\n')

	if t.buf.Len() > 2*outputTail {
		s := t.buf.String()
		t.buf.Reset()
		t.buf.WriteString(s[len(s)-outputTail:])
	}
}
