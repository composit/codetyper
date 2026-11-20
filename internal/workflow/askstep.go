package workflow

import (
	"context"
	"fmt"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// askPrompt is an ask step's stored question.
type askPrompt struct {
	Question string   `json:"question"`
	Step     string   `json:"step"`
	Options  []string `json:"options,omitempty"`
}

// runAsk opens a question for the operator and parks the run; plan
// completes the step when the answer arrives.
func (r *Runner) runAsk(ctx context.Context, run *store.Run, step *Step, rec *store.Step, data *Data) error {
	if r.Inbox == nil {
		return ErrAskUnsupported
	}

	question, err := Render(ctx, step.Name, step.Prompt, data)
	if err != nil {
		return err
	}

	prompt := askPrompt{Question: question, Options: step.Options, Step: step.Name}
	rec.InputJSON = jsonValue(prompt)

	q, err := r.Inbox.Open(ctx, run.ID, rec.ID, store.QuestionAsk, prompt, "asks: "+firstLine(question))
	if err != nil {
		return fmt.Errorf("opening question: %w", err)
	}

	// An ask step never waits in-process: it is deferred from the start.
	if err := r.Store.StampQuestion(ctx, q.ID, "deferred_at"); err != nil {
		return fmt.Errorf("deferring question: %w", err)
	}

	return ErrRunParked
}

// Expire fails runs that have waited past a question's timeout, closing the
// question so it leaves the inbox.
func Expire(ctx context.Context, s *store.Store, now time.Time) ([]string, error) {
	expired, err := s.ExpiredQuestions(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("listing expired questions: %w", err)
	}

	var failed []string

	for i := range expired {
		q := &expired[i]

		if err := s.AnswerQuestion(ctx, q.ID, []byte(`{"expired":true}`)); err != nil {
			return failed, fmt.Errorf("closing expired question %s: %w", q.ID, err)
		}

		run, err := s.GetRun(ctx, q.RunID)
		if err != nil || run.Status.Terminal() {
			continue
		}

		msg := fmt.Sprintf("question %s unanswered for %s", q.ID, now.Sub(q.CreatedAt).Round(time.Minute))
		if err := s.UpdateRunStatus(ctx, q.RunID, store.RunFailed, msg); err != nil {
			return failed, fmt.Errorf("failing run %s: %w", q.RunID, err)
		}

		failed = append(failed, q.RunID)
	}

	return failed, nil
}
