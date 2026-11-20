package workflow

import (
	"context"
	"errors"
	"fmt"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// ErrRunParked is returned when a run is waiting for an answer; it is not a
// failure, the runner just has nothing to do until the answer arrives.
var ErrRunParked = errors.New("workflow: run is waiting for an answer")

// action is what the runner does next, derived from the recorded attempts.
type action struct {
	// resumeOf is the previous attempt to continue from (agent steps).
	resumeOf *store.Step
	// then, when set, is the step to retry after an on_fail resume succeeds.
	then *action
	// prompt overrides the step's templated prompt (resumes and on_fail).
	prompt string
	// idx is the step to run.
	idx int
	// attempt is this attempt's number.
	attempt int
}

// plan derives the next action from the steps recorded so far, so that a
// restarted daemon continues exactly where the previous one stopped.
func plan(ctx context.Context, w *Workflow, steps []store.Step) (*action, error) {
	if len(steps) == 0 {
		return &action{idx: 0, attempt: 1}, nil
	}

	latest := latestByIdx(steps)
	frontier := maxIdx(steps)
	frontierStep := latest[frontier]
	last := &frontierStep

	switch last.Status {
	case store.StepSucceeded:
		return &action{idx: frontier + 1, attempt: 1}, nil
	case store.StepWaiting:
		return nil, ErrRunParked
	case store.StepRunning:
		// The previous runner died mid-step: continue it.
		return continueStep(w, last, countAttempts(steps, frontier)+1), nil
	case store.StepFailed:
		return afterFailure(ctx, w, steps, latest, last)
	default:
		return nil, fmt.Errorf("%w: step %s is %q", ErrUnknownStatus, last.Name, last.Status)
	}
}

// afterFailure handles a failed frontier step: an on_fail resume that has
// not happened yet, one that is in progress, or one that already succeeded.
func afterFailure(_ context.Context, w *Workflow, steps []store.Step, latest map[int]store.Step, failed *store.Step) (*action, error) {
	step := &w.Steps[failed.Idx]
	attempts := countAttempts(steps, failed.Idx)

	if step.OnFail == nil || attempts >= step.OnFail.MaxAttempts {
		return nil, fmt.Errorf("%w: step %s failed after %d attempt(s): %s", ErrStepFailed, step.Name, attempts, failed.Error)
	}

	resumeIdx := w.Index(step.OnFail.ResumeStep)
	retry := &action{idx: failed.Idx, attempt: attempts + 1}

	resumed, ok := latest[resumeIdx]
	if ok && resumed.StartedAt.After(failed.StartedAt) {
		switch resumed.Status {
		case store.StepSucceeded:
			return retry, nil
		case store.StepRunning:
			cont := continueStep(w, &resumed, countAttempts(steps, resumeIdx)+1)
			cont.then = retry

			return cont, nil
		case store.StepFailed, store.StepWaiting:
			return nil, fmt.Errorf("%w: resume of %s after %s failed: %s", ErrStepFailed, resumed.Name, step.Name, resumed.Error)
		}
	}

	previous := latest[resumeIdx]

	return &action{
		idx:      resumeIdx,
		attempt:  countAttempts(steps, resumeIdx) + 1,
		resumeOf: &previous,
		prompt:   failurePrompt(step.Name, failed),
		then:     retry,
	}, nil
}

// continueStep picks up a step whose previous attempt never finished.
func continueStep(w *Workflow, prev *store.Step, attempt int) *action {
	a := &action{idx: prev.Idx, attempt: attempt}

	if w.Steps[prev.Idx].Kind == store.StepAgent && prev.SessionID != "" {
		a.resumeOf = prev
		a.prompt = "The factory restarted while you were working. Continue from where you left off and finish the task as originally instructed."
	}

	return a
}

// failurePrompt is what the resumed agent is told.
func failurePrompt(stepName string, failed *store.Step) string {
	return fmt.Sprintf("The workflow's %q step failed after your changes. Fix the cause in this worktree, "+
		"re-run the project's format, test and lint commands until clean, and return the same JSON as before. "+
		"Do not commit.\n\nFailure output:\n%s", stepName, truncateOutput(failed.Error, failureTail))
}

// latestByIdx keeps the latest attempt per step index.
func latestByIdx(steps []store.Step) map[int]store.Step {
	latest := make(map[int]store.Step)

	for i := range steps {
		st := steps[i]
		if cur, ok := latest[st.Idx]; !ok || st.Attempt > cur.Attempt {
			latest[st.Idx] = st
		}
	}

	return latest
}

func maxIdx(steps []store.Step) int {
	m := 0
	for i := range steps {
		m = max(m, steps[i].Idx)
	}

	return m
}

func countAttempts(steps []store.Step, idx int) int {
	n := 0

	for i := range steps {
		if steps[i].Idx == idx {
			n++
		}
	}

	return n
}
