// Package inbox is the factory's side of a question: it records what the
// agent (or an ask step) needs from the operator, sends a notification,
// waits a bounded time for an answer, and otherwise tells the agent to stop
// so the run can be parked and resumed when the answer arrives.
package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/policy"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

const (
	// DefaultPoll is how often a waiting question re-reads the store; the
	// answer may come from another process (the CLI) via the shared SQLite file.
	DefaultPoll = 2 * time.Second

	// DeniedTimeout is the message the agent reads when nobody decided in time.
	DeniedTimeout = "no operator decision within the wait window; report what you could not do and continue without it"
)

// ErrNoRunningStep is returned when a question arrives for a run with no
// step in progress, which should not happen.
var ErrNoRunningStep = errors.New("inbox: run has no running step")

// Notification is what the operator is told.
type Notification struct {
	Title    string
	Body     string
	ClickURL string
	Tags     []string
}

// Notifier delivers notifications; ntfy in production, a log in tests.
type Notifier interface {
	Notify(ctx context.Context, n *Notification) error
}

// LogNotifier writes notifications to the log.
type LogNotifier struct{}

// Notify logs the notification.
func (LogNotifier) Notify(ctx context.Context, n *Notification) error {
	slog.InfoContext(ctx, "notification", "title", n.Title, "body", n.Body, "url", n.ClickURL)

	return nil
}

// Inbox implements relay.Handler over the store.
type Inbox struct {
	Store    *store.Store
	Notifier Notifier
	// InboxURL is where the operator answers; put in notifications.
	InboxURL string
	// Wait bounds how long a tool call blocks before the question is deferred.
	Wait time.Duration
	// Timeout is how long a question may stay open before its run fails.
	Timeout time.Duration
	// Poll is the answer re-check interval; DefaultPoll when zero.
	Poll time.Duration
}

// AskAnswer is the stored answer shape for ask questions.
type AskAnswer struct {
	Answer string `json:"answer"`
}

// Ask records the question, notifies, and waits up to Wait for an answer.
func (i *Inbox) Ask(ctx context.Context, runID string, req *relay.AskRequest) (*relay.AskResponse, error) {
	q, err := i.open(ctx, runID, store.QuestionAsk, req, "needs an answer: "+req.Question)
	if err != nil {
		return nil, err
	}

	answered, err := i.await(ctx, q, true)
	if err != nil {
		return nil, err
	}

	if answered == nil {
		return &relay.AskResponse{Deferred: true}, nil
	}

	var a AskAnswer
	if err := json.Unmarshal(answered.Answer, &a); err != nil {
		return nil, fmt.Errorf("decoding answer to %s: %w", q.ID, err)
	}

	return &relay.AskResponse{Answer: a.Answer}, nil
}

// Permission allows at once what the running step's own allow rules cover
// (Claude Code refuses compound commands unless every part matches, so
// `go test; echo done` arrives here even with Bash(go *) allowed). Anything
// else is recorded, notified, and waits up to Wait for a decision; without
// one the tool call is denied with a message.
func (i *Inbox) Permission(ctx context.Context, runID string, req *relay.PermissionRequest) (*relay.PermissionDecision, error) {
	step, err := i.runningStep(ctx, runID)
	if err != nil {
		return nil, err
	}

	if policy.Parse(ctx, stepAllowRules(step)).Allows(ctx, req.ToolName, req.Input) {
		slog.InfoContext(ctx, "permission allowed by step rules", "run", runID, "tool", req.ToolName)

		return relay.Allow(req), nil
	}

	q, err := i.Open(ctx, runID, step.ID, store.QuestionPermission, req, "asks permission for "+req.ToolName)
	if err != nil {
		return nil, err
	}

	answered, err := i.await(ctx, q, false)
	if err != nil {
		return nil, err
	}

	if answered == nil {
		// Unlike a question, a permission prompt cannot wait for the operator:
		// the agent needs a decision now. Record the automatic denial so the
		// prompt leaves the inbox and nothing is left pending on the step.
		decision := relay.Deny(DeniedTimeout)
		if errClose := i.Store.AnswerQuestion(context.WithoutCancel(ctx), q.ID, mustJSON(decision)); errClose != nil {
			slog.WarnContext(ctx, "closing timed-out permission", "question", q.ID, "error", errClose)
		}

		return decision, nil
	}

	var d relay.PermissionDecision
	if err := json.Unmarshal(answered.Answer, &d); err != nil {
		return nil, fmt.Errorf("decoding decision for %s: %w", q.ID, err)
	}

	if d.Behavior == relay.BehaviorAllow && len(d.UpdatedInput) == 0 {
		d.UpdatedInput = req.Input
	}

	return &d, nil
}

// Open records a question for a step directly (ask steps) and notifies.
func (i *Inbox) Open(ctx context.Context, runID, stepID string, kind store.QuestionKind, prompt any, summary string) (*store.Question, error) {
	raw, err := json.Marshal(prompt)
	if err != nil {
		return nil, fmt.Errorf("encoding question: %w", err)
	}

	now := time.Now()
	q := &store.Question{
		ID:        store.NewID(),
		RunID:     runID,
		StepID:    stepID,
		Kind:      kind,
		CreatedAt: now,
		TimeoutAt: now.Add(i.Timeout),
		Prompt:    raw,
	}

	if err := i.Store.CreateQuestion(ctx, q); err != nil {
		return nil, fmt.Errorf("recording question: %w", err)
	}

	i.notify(ctx, q, summary)

	return q, nil
}

func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}

	return data
}

// open records a question against the run's running step.
func (i *Inbox) open(ctx context.Context, runID string, kind store.QuestionKind, prompt any, summary string) (*store.Question, error) {
	step, err := i.runningStep(ctx, runID)
	if err != nil {
		return nil, err
	}

	return i.Open(ctx, runID, step.ID, kind, prompt, summary)
}

// runningStep returns the run's step in progress.
func (i *Inbox) runningStep(ctx context.Context, runID string) (*store.Step, error) {
	step, err := i.Store.LastStep(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNoRunningStep, runID, err)
	}

	if step.Status != store.StepRunning {
		return nil, fmt.Errorf("%w: %s (last step %s is %s)", ErrNoRunningStep, runID, step.Name, step.Status)
	}

	return step, nil
}

// stepAllowRules reads the allow rules the runner recorded on the step.
func stepAllowRules(step *store.Step) []string {
	var in struct {
		AllowedTools []string `json:"allowed_tools"`
	}

	if err := json.Unmarshal(step.InputJSON, &in); err != nil {
		return nil
	}

	return in.AllowedTools
}

func (i *Inbox) notify(ctx context.Context, q *store.Question, summary string) {
	run, err := i.Store.GetRun(ctx, q.RunID)
	title := "codetyper run"

	if err == nil {
		title = "codetyper: " + run.Task.Title
	}

	n := &Notification{Title: title, Body: summary, ClickURL: i.InboxURL, Tags: []string{"question", string(q.Kind)}}

	if err := i.Notifier.Notify(ctx, n); err != nil {
		slog.WarnContext(ctx, "notifying operator", "question", q.ID, "error", err)

		return
	}

	if err := i.Store.StampQuestion(ctx, q.ID, "notified_at"); err != nil {
		slog.WarnContext(ctx, "stamping notification", "question", q.ID, "error", err)
	}
}

// await polls for an answer until Wait elapses or ctx ends. It returns the
// answered question, or nil on timeout (after stamping the question deferred
// when defer is set, which parks the run until the answer arrives).
func (i *Inbox) await(ctx context.Context, q *store.Question, deferOnTimeout bool) (*store.Question, error) {
	poll := i.Poll
	if poll <= 0 {
		poll = DefaultPoll
	}

	deadline := time.Now().Add(i.Wait)
	ticker := time.NewTicker(poll)

	defer ticker.Stop()

	for {
		current, err := i.Store.GetQuestion(ctx, q.ID)
		if err != nil {
			return nil, fmt.Errorf("checking question: %w", err)
		}

		if current.Answered() {
			return current, nil
		}

		if time.Now().After(deadline) {
			if !deferOnTimeout {
				return nil, nil //nolint:nilnil // "no answer in time" is the documented outcome
			}

			if err := i.Store.StampQuestion(context.WithoutCancel(ctx), q.ID, "deferred_at"); err != nil {
				return nil, fmt.Errorf("deferring question: %w", err)
			}

			slog.InfoContext(ctx, "question deferred", "question", q.ID, "wait", i.Wait)

			return nil, nil //nolint:nilnil // "no answer yet" is the documented outcome
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for answer to %s: %w", q.ID, ctx.Err())
		case <-ticker.C:
		}
	}
}
