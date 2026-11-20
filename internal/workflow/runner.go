package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/logging"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

const (
	shortIDLen  = 8
	eventBuffer = 256
	// failureTail is how much of a failed command's output the resumed agent sees.
	failureTail = 8 * 1024
	// outputTail is how much command output is kept as a step's output.
	outputTail = 32 * 1024
)

// Runner errors.
var (
	ErrStepFailed     = errors.New("workflow: step failed")
	ErrDailyCap       = errors.New("workflow: daily spending cap reached")
	ErrAskUnsupported = errors.New("workflow: ask steps need an inbox")
	ErrRunTerminal    = errors.New("workflow: run already finished")
	ErrUnknownStatus  = errors.New("workflow: step has an unknown status")
)

// Relayer gives an agent step a way to ask questions: it points the spec at
// a relay for the run and returns a function that revokes the access.
type Relayer interface {
	Attach(ctx context.Context, runID string, spec *agent.Spec) (func(), error)
}

// RelayServer adapts relay.Server to Relayer.
type RelayServer struct {
	Server  *relay.Server
	BaseURL string
}

// Attach registers the run and configures the spec.
func (r *RelayServer) Attach(ctx context.Context, runID string, spec *agent.Spec) (func(), error) {
	token, err := r.Server.Register(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("registering run with relay: %w", err)
	}

	relay.Attach(spec, r.BaseURL, token)

	return func() { r.Server.Unregister(ctx, runID) }, nil
}

// Runner executes runs: one goroutine per run calls Run, which walks the
// workflow from wherever the recorded attempts left off to a terminal state
// or to a parked question.
type Runner struct {
	Store  *store.Store
	Agent  agent.Agent
	Loader *Loader
	Repos  *typer.Repos
	Exec   Executor
	// Relay is optional; without it agent steps cannot ask questions.
	Relay Relayer
	// Inbox records ask steps' questions; required for workflows with them.
	Inbox *inbox.Inbox
	// Env is the base environment for agent processes (token, timeouts).
	Env map[string]string
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Levers are the factory defaults and caps.
	Levers LeverPolicy
	// DailyCapUSD stops new steps once today's spend reaches it; 0 disables.
	DailyCapUSD float64
}

// Run drives one run. It returns nil when the run reached a terminal state
// or parked on a question (ErrRunParked is swallowed: parking is normal),
// and an error only when the factory itself could not proceed (the run is
// then failed or re-queued, as appropriate).
func (r *Runner) Run(ctx context.Context, runID string) error {
	ctx = logging.WithRunID(ctx, runID)

	run, err := r.Store.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("loading run: %w", err)
	}

	if run.Status.Terminal() {
		return fmt.Errorf("%w: %s is %s", ErrRunTerminal, runID, run.Status)
	}

	w, err := r.workflowFor(ctx, run)
	if err != nil {
		return r.fail(ctx, run, err)
	}

	if err := r.Store.UpdateRunStatus(ctx, run.ID, store.RunRunning, ""); err != nil {
		return fmt.Errorf("starting run: %w", err)
	}

	if err := r.prepareWorktree(ctx, run); err != nil {
		return r.fail(ctx, run, err)
	}

	return r.settle(ctx, run, r.loop(ctx, run, w))
}

// settle turns the loop's outcome into the run's final state.
func (r *Runner) settle(ctx context.Context, run *store.Run, err error) error {
	switch {
	case err == nil:
		return r.finish(ctx, run, store.RunSucceeded, "")
	case errors.Is(err, ErrRunParked):
		return r.finish(ctx, run, store.RunWaiting, "")
	case errors.Is(err, ErrDailyCap):
		slog.WarnContext(ctx, "daily cap reached; run re-queued", "run", run.ID)

		if errQ := r.Store.UpdateRunStatus(ctx, run.ID, store.RunQueued, ""); errQ != nil {
			return errors.Join(err, errQ)
		}

		return err
	case ctx.Err() != nil:
		// Shutting down: leave the run as it is so a restart resumes it.
		return fmt.Errorf("run %s interrupted: %w", run.ID, ctx.Err())
	default:
		return r.fail(ctx, run, err)
	}
}

// loop runs steps until the workflow ends, a step fails for good, or a
// question parks the run.
func (r *Runner) loop(ctx context.Context, run *store.Run, w *Workflow) error {
	for {
		steps, err := r.Store.ListSteps(ctx, run.ID)
		if err != nil {
			return fmt.Errorf("listing steps: %w", err)
		}

		deliveries, err := r.pendingDeliveries(ctx, steps)
		if err != nil {
			return err
		}

		act, err := plan(ctx, w, steps, deliveries)
		if err != nil {
			return err
		}

		if act.idx >= len(w.Steps) {
			return nil
		}

		if err := r.chain(ctx, run, w, steps, act); err != nil {
			return err
		}
	}
}

// chain executes an action and, when it has a follow-up (the retry after an
// on_fail resume), that too. A plain step failure is returned as nil so that
// plan decides whether on_fail applies; a failed resume is final.
func (r *Runner) chain(ctx context.Context, run *store.Run, w *Workflow, steps []store.Step, act *action) error {
	for a := act; a != nil; a = a.then {
		err := r.execute(ctx, run, w, steps, a)

		switch {
		case err == nil:
		case errors.Is(err, ErrBudgetExhausted):
			// Not a step's fault; no on_fail can help.
			return err
		case errors.Is(err, ErrStepFailed) && a.then == nil:
			return nil
		default:
			return err
		}

		if a.then == nil {
			return nil
		}

		// The retry needs the attempt count the resume just changed.
		if steps, err = r.Store.ListSteps(ctx, run.ID); err != nil {
			return fmt.Errorf("listing steps: %w", err)
		}
	}

	return nil
}

// pendingDeliveries fetches the frontier step's deferred questions when it
// is waiting; plan needs them to decide whether the run can continue.
func (r *Runner) pendingDeliveries(ctx context.Context, steps []store.Step) ([]store.Question, error) {
	if len(steps) == 0 {
		return nil, nil
	}

	latest := latestByIdx(steps)
	frontier := latest[maxIdx(steps)]

	if frontier.Status != store.StepWaiting {
		return nil, nil
	}

	qs, err := r.Store.PendingDeliveries(ctx, frontier.ID)
	if err != nil {
		return nil, fmt.Errorf("checking questions: %w", err)
	}

	return qs, nil
}

// execute runs one step attempt and records it. It returns ErrStepFailed
// (wrapped) when the step itself failed, other errors for factory trouble.
func (r *Runner) execute(ctx context.Context, run *store.Run, w *Workflow, prior []store.Step, a *action) error {
	step := &w.Steps[a.idx]

	if a.completeAsk != nil {
		return r.completeAsk(ctx, a)
	}

	if err := r.checkDailyCap(ctx); err != nil {
		return err
	}

	data, err := NewData(ctx, run, prior)
	if err != nil {
		return err
	}

	rec := &store.Step{ID: store.NewID(), RunID: run.ID, Idx: a.idx, Name: step.Name, Kind: step.Kind, Attempt: a.attempt}
	if a.resumeOf != nil {
		rec.SessionID = a.resumeOf.SessionID
	}

	if err := r.Store.CreateStep(ctx, rec); err != nil {
		return fmt.Errorf("recording step: %w", err)
	}

	if err := r.markDelivered(ctx, a.deliver); err != nil {
		return err
	}

	ctx = logging.WithStepID(ctx, rec.ID)

	slog.InfoContext(ctx, "step starting", "step", step.Name, "kind", step.Kind, "attempt", a.attempt, "resume", a.resumeOf != nil)

	return r.recordOutcome(ctx, run, rec, r.dispatch(ctx, run, w, step, rec, data, a))
}

// completeAsk finishes a waiting ask step with the operator's answer.
func (r *Runner) completeAsk(ctx context.Context, a *action) error {
	rec := a.completeAsk
	now := r.now()
	rec.FinishedAt = &now
	rec.Status = store.StepSucceeded
	rec.OutputJSON = a.deliver[len(a.deliver)-1].Answer

	if err := r.Store.UpdateStep(ctx, rec); err != nil {
		return fmt.Errorf("completing ask step %s: %w", rec.Name, err)
	}

	slog.InfoContext(logging.WithStepID(ctx, rec.ID), "ask step answered", "step", rec.Name, "answer", string(rec.OutputJSON))

	return r.markDelivered(ctx, a.deliver)
}

// markDelivered stamps the questions whose answers a step has now received.
func (r *Runner) markDelivered(ctx context.Context, qs []store.Question) error {
	for i := range qs {
		if err := r.Store.StampQuestion(ctx, qs[i].ID, "delivered_at"); err != nil {
			return fmt.Errorf("marking question delivered: %w", err)
		}
	}

	return nil
}

// dispatch runs the step body for its kind.
func (r *Runner) dispatch(ctx context.Context, run *store.Run, w *Workflow, step *Step, rec *store.Step, data *Data, a *action) error {
	switch step.Kind {
	case store.StepCommand:
		return r.runCommand(ctx, run, step, rec, data)
	case store.StepAgent:
		return r.runAgent(ctx, run, w, step, rec, data, a)
	case store.StepAsk:
		return r.runAsk(ctx, run, step, rec, data)
	default:
		return fmt.Errorf("%w: %q", ErrStepKind, step.Kind)
	}
}

// recordOutcome writes the attempt's final state and classifies the error.
func (r *Runner) recordOutcome(ctx context.Context, run *store.Run, rec *store.Step, stepErr error) error {
	now := r.now()
	rec.FinishedAt = &now
	rec.Status = classify(stepErr)

	if stepErr == nil && rec.Status != store.StepSucceeded {
		stepErr = ErrStepFailed
	}

	if stepErr != nil && rec.Status == store.StepFailed {
		rec.Error = stepErr.Error()
	}

	if err := r.persistOutcome(context.WithoutCancel(ctx), run, rec); err != nil {
		return err
	}

	switch rec.Status {
	case store.StepSucceeded:
		return nil
	case store.StepWaiting:
		return ErrRunParked
	case store.StepFailed, store.StepRunning:
		return fmt.Errorf("%w: %s: %w", ErrStepFailed, rec.Name, stepErr)
	default:
		return fmt.Errorf("%w: %s: %w", ErrStepFailed, rec.Name, stepErr)
	}
}

// persistOutcome stores the finished attempt and adds its cost to the run.
func (r *Runner) persistOutcome(ctx context.Context, run *store.Run, rec *store.Step) error {
	if err := r.Store.UpdateStep(ctx, rec); err != nil {
		return fmt.Errorf("recording step %s: %w", rec.Name, err)
	}

	if rec.CostUSD > 0 {
		if err := r.Store.AddRunCost(ctx, run.ID, rec.CostUSD); err != nil {
			return fmt.Errorf("recording run cost: %w", err)
		}
	}

	slog.InfoContext(ctx, "step finished", "step", rec.Name, "status", rec.Status, "cost_usd", rec.CostUSD, "error", rec.Error)

	return nil
}

// classify maps a step body's error to the attempt's status.
func classify(err error) store.StepStatus {
	switch {
	case err == nil:
		return store.StepSucceeded
	case errors.Is(err, ErrRunParked):
		return store.StepWaiting
	default:
		return store.StepFailed
	}
}

func (r *Runner) workflowFor(ctx context.Context, run *store.Run) (*Workflow, error) {
	if run.WorkflowYAML != "" {
		w, err := Parse(ctx, []byte(run.WorkflowYAML))
		if err != nil {
			return nil, fmt.Errorf("run's workflow snapshot: %w", err)
		}

		return w, nil
	}

	w, raw, err := r.Loader.Load(ctx, run.Workflow)
	if err != nil {
		return nil, err
	}

	if err := r.Store.SetRunWorkflowYAML(ctx, run.ID, string(raw)); err != nil {
		return nil, fmt.Errorf("snapshotting workflow: %w", err)
	}

	run.WorkflowYAML = string(raw)

	return w, nil
}

func (r *Runner) prepareWorktree(ctx context.Context, run *store.Run) error {
	if err := r.Repos.Ensure(ctx, run.Repo); err != nil {
		return fmt.Errorf("ensuring repository %s: %w", run.Repo, err)
	}

	dir, err := r.Repos.AddWorktree(ctx, run.Repo, run.Base, run.Branch)
	if err != nil {
		return fmt.Errorf("adding worktree: %w", err)
	}

	if dir != run.Worktree {
		if err := r.Store.SetRunWorktree(ctx, run.ID, dir); err != nil {
			return fmt.Errorf("recording worktree: %w", err)
		}

		run.Worktree = dir
	}

	return nil
}

func (r *Runner) checkDailyCap(ctx context.Context) error {
	if r.DailyCapUSD <= 0 {
		return nil
	}

	now := r.now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	spent, err := r.Store.CostSince(ctx, start)
	if err != nil {
		return fmt.Errorf("checking daily spend: %w", err)
	}

	if spent >= r.DailyCapUSD {
		return fmt.Errorf("%w: $%.2f of $%.2f", ErrDailyCap, spent, r.DailyCapUSD)
	}

	return nil
}

func (r *Runner) fail(ctx context.Context, run *store.Run, cause error) error {
	slog.ErrorContext(ctx, "run failed", "run", run.ID, "error", cause)

	if err := r.finish(ctx, run, store.RunFailed, cause.Error()); err != nil {
		return errors.Join(cause, err)
	}

	return cause
}

func (r *Runner) finish(ctx context.Context, run *store.Run, status store.RunStatus, msg string) error {
	if err := r.Store.UpdateRunStatus(context.WithoutCancel(ctx), run.ID, status, msg); err != nil {
		return fmt.Errorf("finishing run: %w", err)
	}

	slog.InfoContext(ctx, "run "+string(status), "run", run.ID, "branch", run.Branch)

	return nil
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}

	return time.Now()
}

// record drains events into the store until the channel closes.
func (r *Runner) record(ctx context.Context, runID, stepID string, events <-chan agent.Event) {
	ctx = context.WithoutCancel(ctx)

	for ev := range events {
		if err := r.Store.AppendEvent(ctx, &store.Event{RunID: runID, StepID: stepID, TS: ev.Time, Kind: string(ev.Kind), Payload: ev.Payload}); err != nil {
			slog.WarnContext(ctx, "recording event", "error", err)
		}
	}
}

// truncateOutput keeps the tail of s, which is where failures show.
func truncateOutput(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return "…" + s[len(s)-n:]
}

func jsonValue(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}

	return data
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")

	return line
}
