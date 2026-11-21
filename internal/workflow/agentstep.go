package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// systemPrompt is appended to every agent step's system prompt.
const systemPrompt = `You run unattended inside the codetyper software factory, in a git worktree of the repository {{ .run.repo }} ` +
	`on branch {{ .run.branch }} (forked from {{ .run.base }}). Nobody is watching the terminal. ` +
	`If a decision is genuinely the operator's to make, call the ask_user tool and wait for the answer; never use AskUserQuestion. ` +
	`If ask_user reports that the answer is deferred, summarize your state in your final message and stop. ` +
	`Do not commit, push, switch branches, or touch anything outside this worktree: the workflow does those.`

// agentInput is what gets stored as an agent step's input.
type agentInput struct {
	Prompt       string   `json:"prompt"`
	SessionID    string   `json:"session_id"`
	AllowedTools []string `json:"allowed_tools,omitempty"`
	Levers       Levers   `json:"levers"`
	Resume       bool     `json:"resume,omitempty"`
	HasSchema    bool     `json:"has_schema,omitempty"`
}

// runAgent runs one agent turn for the step and copies the result onto rec.
func (r *Runner) runAgent(ctx context.Context, run *store.Run, w *Workflow, step *Step, rec *store.Step, data *Data, a *action) error {
	spec, levers, err := r.agentSpec(ctx, run, w, step, data, a)
	if err != nil {
		return err
	}

	rec.SessionID = spec.SessionID
	rec.InputJSON = jsonValue(agentInput{
		Levers: levers, Prompt: spec.Prompt, SessionID: spec.SessionID,
		AllowedTools: spec.AllowedTools, Resume: spec.Resume, HasSchema: len(spec.JSONSchema) > 0,
	})

	if errUpd := r.Store.UpdateStep(ctx, rec); errUpd != nil {
		return fmt.Errorf("recording step input: %w", errUpd)
	}

	execFn, env, err := r.Exec.Exec(ctx, run, step, rec.Attempt)
	if err != nil {
		return fmt.Errorf("preparing executor: %w", err)
	}

	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		spec.Env[k] = v
	}

	if r.Relay != nil {
		release, errAttach := r.Relay.Attach(ctx, run.ID, spec)
		if errAttach != nil {
			return fmt.Errorf("attaching relay: %w", errAttach)
		}
		defer release()
	}

	events := make(chan agent.Event, eventBuffer)
	done := make(chan struct{})

	go func() {
		defer close(done)

		r.record(ctx, run.ID, rec.ID, events)
	}()

	turn, runErr := r.Agent.Run(ctx, spec, execFn, events)

	close(events)
	<-done

	return r.finishAgentTurn(ctx, rec, spec, turn, runErr)
}

// finishAgentTurn records the turn and decides whether the step succeeded,
// failed, or parked the run.
func (r *Runner) finishAgentTurn(ctx context.Context, rec *store.Step, spec *agent.Spec, turn *agent.Turn, runErr error) error {
	if turn != nil {
		applyTurn(rec, turn)

		if err := r.chargeDelta(ctx, rec, spec, turn); err != nil {
			return err
		}
	}

	// A question the relay deferred during this turn parks the run whatever
	// the turn reported: the agent was told to stop and wait.
	pending, err := r.Store.PendingDeliveries(ctx, rec.ID)
	if err != nil {
		return fmt.Errorf("checking questions: %w", err)
	}

	if len(pending) > 0 {
		return ErrRunParked
	}

	if runErr != nil {
		return fmt.Errorf("agent turn: %w", runErr)
	}

	if turn == nil {
		return fmt.Errorf("agent turn: %w", agent.ErrNoResult)
	}

	if !turn.Succeeded() {
		return fmt.Errorf("%w: agent reported %s: %s", ErrStepFailed, turn.Subtype, firstLine(turn.ResultText))
	}

	return nil
}

// agentSpec resolves the prompt, levers and permissions for an agent attempt.
func (r *Runner) agentSpec(ctx context.Context, run *store.Run, w *Workflow, step *Step, data *Data, a *action) (*agent.Spec, Levers, error) {
	spent, err := r.Store.RunCost(ctx, run.ID)
	if err != nil {
		return nil, Levers{}, fmt.Errorf("reading run cost: %w", err)
	}

	levers, err := r.Levers.Resolve(ctx, &w.Defaults, step, &run.Task, run.BudgetUSD-spent)
	if err != nil {
		return nil, Levers{}, err
	}

	prompt := a.prompt
	if prompt == "" {
		if prompt, err = Render(ctx, step.Name, step.Prompt, data); err != nil {
			return nil, Levers{}, err
		}
	}

	system, err := Render(ctx, "system", systemPrompt, data)
	if err != nil {
		return nil, Levers{}, err
	}

	schema, err := step.Schema()
	if err != nil {
		return nil, Levers{}, err
	}

	spec := &agent.Spec{
		Env:                make(map[string]string, len(r.Env)),
		WorkDir:            run.Worktree,
		Prompt:             prompt,
		AppendSystemPrompt: system,
		SessionID:          store.NewID(),
		Model:              levers.Model,
		Effort:             levers.Effort,
		BudgetUSD:          levers.BudgetUSD,
		MaxTurns:           levers.MaxTurns,
		JSONSchema:         schema,
		AllowedTools:       append([]string{"mcp__" + relay.ServerName + "__" + relay.ToolAsk}, step.Allow...),
		DisallowedTools:    []string{"AskUserQuestion"},
	}

	maps.Copy(spec.Env, r.Env)

	if a.resumeOf != nil && a.resumeOf.SessionID != "" {
		spec.SessionID = a.resumeOf.SessionID
		spec.Resume = true
	}

	return spec, levers, nil
}

// chargeDelta turns a resumed session's running total into this attempt's
// own cost. Claude Code reports total_cost_usd for the whole session on a
// resumed run (usage and num_turns stay per invocation); the earlier
// attempts already carry their share. A total below what was recorded (a
// killed run loses its totals) charges nothing rather than a negative sum.
func (r *Runner) chargeDelta(ctx context.Context, rec *store.Step, spec *agent.Spec, turn *agent.Turn) error {
	if !spec.Resume {
		return nil
	}

	prior, err := r.Store.SessionCost(ctx, spec.SessionID, rec.ID)
	if err != nil {
		return fmt.Errorf("reading session cost: %w", err)
	}

	rec.CostUSD = max(0, turn.CostUSD-prior)

	slog.InfoContext(ctx, "resumed session cost", "session_total_usd", turn.CostUSD, "prior_usd", prior, "attempt_usd", rec.CostUSD)

	return nil
}

// applyTurn copies a turn's result and metrics onto the step record.
func applyTurn(rec *store.Step, turn *agent.Turn) {
	if turn.SessionID != "" {
		rec.SessionID = turn.SessionID
	}

	rec.Subtype = turn.Subtype
	rec.CostUSD = turn.CostUSD
	rec.InputTokens = turn.Usage.InputTokens
	rec.OutputTokens = turn.Usage.OutputTokens
	rec.CacheReadTokens = turn.Usage.CacheReadTokens
	rec.CacheWriteTokens = turn.Usage.CacheWriteTokens
	rec.NumTurns = turn.NumTurns
	rec.DurationMS = turn.DurationMS

	switch {
	case len(turn.StructuredOutput) > 0:
		rec.OutputJSON = turn.StructuredOutput
	case turn.ResultText != "":
		rec.OutputJSON = jsonValue(turn.ResultText)
	}
}
