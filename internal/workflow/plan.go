package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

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
	// completeAsk, when set, is the waiting ask step whose answer arrived;
	// no process runs, the step is finished with the answer as output.
	completeAsk *store.Step
	// prompt overrides the step's templated prompt (resumes and on_fail).
	prompt string
	// deliver are the answered questions this action hands to the step.
	deliver []store.Question
	// idx is the step to run.
	idx int
	// attempt is this attempt's number.
	attempt int
}

// plan derives the next action from the steps recorded so far, so that a
// restarted daemon continues exactly where the previous one stopped.
// deliveries are the frontier step's deferred questions (answered or not),
// consulted only when that step is waiting.
func plan(ctx context.Context, w *Workflow, steps []store.Step, deliveries []store.Question) (*action, error) {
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
		return afterAnswers(w, last, deliveries, countAttempts(steps, frontier))
	case store.StepRunning:
		// The previous runner died mid-step: continue it.
		return continueStep(w, last, countAttempts(steps, frontier)+1), nil
	case store.StepFailed:
		return afterFailure(ctx, w, steps, latest, last)
	default:
		return nil, fmt.Errorf("%w: step %s is %q", ErrUnknownStatus, last.Name, last.Status)
	}
}

// afterAnswers resumes a parked step once every deferred question has an
// answer: an agent step continues its session with the answers as its
// prompt, an ask step is simply completed with the answer.
func afterAnswers(w *Workflow, waiting *store.Step, deliveries []store.Question, attempts int) (*action, error) {
	if len(deliveries) == 0 {
		return nil, fmt.Errorf("%w: step %s is waiting but has no pending question", ErrRunParked, waiting.Name)
	}

	for i := range deliveries {
		if !deliveries[i].Answered() {
			return nil, ErrRunParked
		}
	}

	if w.Steps[waiting.Idx].Kind == store.StepAsk {
		return &action{idx: waiting.Idx, attempt: waiting.Attempt, completeAsk: waiting, deliver: deliveries}, nil
	}

	return &action{
		idx:      waiting.Idx,
		attempt:  attempts + 1,
		resumeOf: waiting,
		prompt:   answersPrompt(deliveries),
		deliver:  deliveries,
	}, nil
}

// answersPrompt is what a resumed agent is told.
func answersPrompt(qs []store.Question) string {
	var b strings.Builder

	b.WriteString("The operator has answered:\n")

	for i := range qs {
		fmt.Fprintf(&b, "\nQ: %s\nA: %s\n", questionText(&qs[i]), answerText(&qs[i]))
	}

	b.WriteString("\nContinue the task from where you stopped and finish it as originally instructed.")

	return b.String()
}

// questionText extracts the question from a stored prompt.
func questionText(q *store.Question) string {
	var p struct {
		Question string `json:"question"`
		ToolName string `json:"tool_name"`
	}

	if err := json.Unmarshal(q.Prompt, &p); err == nil {
		if p.Question != "" {
			return p.Question
		}

		if p.ToolName != "" {
			return "permission for " + p.ToolName
		}
	}

	return string(q.Prompt)
}

// answerText extracts the operator's answer from a stored answer.
func answerText(q *store.Question) string {
	var a struct {
		Answer   string `json:"answer"`
		Behavior string `json:"behavior"`
		Message  string `json:"message"`
	}

	if err := json.Unmarshal(q.Answer, &a); err == nil {
		switch {
		case a.Answer != "":
			return a.Answer
		case a.Behavior != "":
			return strings.TrimSpace(a.Behavior + " " + a.Message)
		}
	}

	return string(q.Answer)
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
