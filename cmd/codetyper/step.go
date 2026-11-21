package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
	"git.sr.ht/~mr_mattr/codetyper/internal/logging"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

// Step command errors.
var (
	ErrNoPrompt    = errors.New("a prompt is required: --prompt or --prompt-file")
	ErrBadExecMode = errors.New("--exec must be host or podman")
)

const (
	execHost   = "host"
	execPodman = "podman"

	resultPreview = 400
	eventBuffer   = 256
)

type stepFlags struct {
	dir            string
	repo           string
	base           string
	branch         string
	prompt         string
	promptFile     string
	model          string
	effort         string
	schemaFile     string
	resume         string
	execMode       string
	image          string
	mcpURL         string
	mcpToken       string
	permissionTool string
	permissionMode string
	settings       string
	relayAskAnswer string
	allow          []string
	disallow       []string
	relayAskDelay  time.Duration
	budget         float64
	maxTurns       int
	raw            bool
	relay          bool
	relayAllow     bool
	keep           bool
}

func (a *app) newStepCmd() *cobra.Command {
	f := &stepFlags{}

	cmd := &cobra.Command{
		Use:   "step",
		Short: "Run one agent turn outside a workflow (development aid)",
		Long: `Runs a single headless Claude Code turn in a directory, on the host or in a
project container, records it as a one-step run, and prints what it cost.
This is the probe used to learn the agent protocol; workflows use the same
driver.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runStep(cmd, f)
		},
	}

	cmd.Flags().StringVarP(&f.dir, "dir", "C", ".", "working directory for the agent (ignored with --repo)")
	cmd.Flags().StringVar(&f.repo, "repo", "", "run in a fresh worktree of this factory repository (~/repos/<repo>)")
	cmd.Flags().StringVar(&f.base, "base", "main", "branch the worktree forks from (with --repo)")
	cmd.Flags().StringVar(&f.branch, "branch", "", "branch name for the worktree (default factory/step-<id>)")
	cmd.Flags().BoolVar(&f.keep, "keep", false, "keep the worktree and branch after the step (with --repo)")
	cmd.Flags().StringVarP(&f.prompt, "prompt", "p", "", "the prompt")
	cmd.Flags().StringVar(&f.promptFile, "prompt-file", "", "read the prompt from this file")
	cmd.Flags().StringVar(&f.model, "model", "", "model (default: factory default)")
	cmd.Flags().StringVar(&f.effort, "effort", "", "effort (default: factory default)")
	cmd.Flags().Float64Var(&f.budget, "budget", 0, "max budget in USD (default: factory default)")
	cmd.Flags().IntVar(&f.maxTurns, "max-turns", 0, "max agentic turns (default: factory default)")
	cmd.Flags().StringVar(&f.schemaFile, "schema", "", "JSON schema file for structured output")
	cmd.Flags().StringVar(&f.resume, "resume", "", "resume this session id instead of starting a new one")
	cmd.Flags().StringVar(&f.execMode, "exec", execHost, "where to run the agent: host or podman")
	cmd.Flags().StringVar(&f.image, "image", "", "container image for --exec podman (default localhost/<dir name>-dev:latest)")
	cmd.Flags().StringVar(&f.mcpURL, "mcp-url", "", "HTTP MCP server to offer the agent as 'codetyper'")
	cmd.Flags().StringVar(&f.mcpToken, "mcp-token", "", "bearer token for --mcp-url (default $CODETYPER_MCP_TOKEN)")
	cmd.Flags().StringVar(&f.permissionTool, "permission-tool", "", "MCP tool that answers permission prompts, e.g. mcp__codetyper__permission")
	cmd.Flags().StringVar(&f.permissionMode, "permission-mode", "", "Claude Code permission mode (default acceptEdits)")
	cmd.Flags().StringVar(&f.settings, "settings", "", "settings file passed with --settings (host mode)")
	cmd.Flags().StringArrayVar(&f.allow, "allow", nil, "permission rule to allow, e.g. 'Bash(just *)' (repeatable)")
	cmd.Flags().StringArrayVar(&f.disallow, "disallow", []string{"AskUserQuestion"}, "tool to disallow (repeatable)")
	cmd.Flags().BoolVar(&f.raw, "raw", false, "echo every protocol line to stdout and stderr lines to stderr")
	cmd.Flags().BoolVar(&f.relay, "relay", false, "offer the agent an in-process relay (ask_user + permission tool) with a scripted operator")
	cmd.Flags().DurationVar(&f.relayAskDelay, "relay-ask-delay", 0, "how long the scripted operator waits before answering ask_user")
	cmd.Flags().StringVar(&f.relayAskAnswer, "relay-ask-answer", "yes", "what the scripted operator answers")
	cmd.Flags().BoolVar(&f.relayAllow, "relay-allow", false, "make the scripted operator allow permission requests (it denies by default)")

	return cmd
}

func (a *app) runStep(cmd *cobra.Command, f *stepFlags) error {
	ctx := cmd.Context()

	ws, err := a.workspace(ctx, f)
	if err != nil {
		return err
	}
	defer ws.cleanup(ctx)

	spec, run, err := a.prepareStep(ctx, f, ws)
	if err != nil {
		return err
	}

	s, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	defer closeStore(ctx, s)

	r, st, err := recordStepStart(ctx, s, spec, firstNonEmpty(ws.repo, filepath.Base(ws.dir)))
	if err != nil {
		return err
	}

	ctx = logging.WithStepID(logging.WithRunID(ctx, r.ID), st.ID)

	rl, err := maybeStartRelay(ctx, s, r.ID, f, spec)
	if err != nil {
		return err
	}

	if rl != nil {
		defer rl.stop(ctx)
	}

	slog.InfoContext(ctx, "step starting", "exec", f.execMode, "dir", spec.WorkDir, "session_id", spec.SessionID, "model", spec.Model)

	driver := claudecode.New(claudecode.Options{PermissionMode: f.permissionMode, SettingsFile: f.settings})

	turn, runErr := runRecorded(ctx, s, r.ID, st.ID, f.raw, cmd, func(events chan<- agent.Event) (*agent.Turn, error) {
		return driver.Run(ctx, spec, run, events)
	})

	// The turn may have ended because ctx was canceled; what it reported
	// still has to be recorded.
	if err := recordStepEnd(context.WithoutCancel(ctx), s, r, st, turn, runErr, spec.Resume); err != nil {
		return err
	}

	if rl != nil {
		rl.report(cmd.OutOrStdout())
	}

	if runErr != nil {
		return fmt.Errorf("agent turn: %w", runErr)
	}

	return printTurn(cmd.OutOrStdout(), st, turn)
}

// prepareStep builds the spec and picks the executor for a workspace.
func (a *app) prepareStep(ctx context.Context, f *stepFlags, ws *workspace) (*agent.Spec, agent.Exec, error) {
	spec, err := a.stepSpec(ctx, f, ws.dir)
	if err != nil {
		return nil, nil, err
	}

	run, err := a.stepExec(ctx, f, ws)
	if err != nil {
		return nil, nil, err
	}

	return spec, run, nil
}

// stepSpec resolves flags, factory defaults and caps into an agent.Spec.
func (a *app) stepSpec(ctx context.Context, f *stepFlags, dir string) (*agent.Spec, error) {
	prompt, err := readPrompt(f)
	if err != nil {
		return nil, err
	}

	spec := &agent.Spec{
		WorkDir:         dir,
		Prompt:          prompt,
		SessionID:       store.NewID(),
		Model:           firstNonEmpty(f.model, a.cfg.Defaults.Model),
		Effort:          firstNonEmpty(f.effort, a.cfg.Defaults.Effort),
		BudgetUSD:       min(firstPositive(f.budget, a.cfg.Defaults.BudgetUSD), a.cfg.Caps.BudgetUSD),
		MaxTurns:        min(firstPositiveInt(f.maxTurns, a.cfg.Defaults.MaxTurns), a.cfg.Caps.MaxTurns),
		PermissionTool:  f.permissionTool,
		AllowedTools:    f.allow,
		DisallowedTools: f.disallow,
		Env:             typer.AgentEnv(ctx, a.cfg.Claude.Token, a.cfg.Questions.Wait),
	}

	if f.resume != "" {
		spec.SessionID = f.resume
		spec.Resume = true
	}

	if f.schemaFile != "" {
		schema, err := os.ReadFile(filepath.Clean(f.schemaFile))
		if err != nil {
			return nil, fmt.Errorf("reading --schema: %w", err)
		}

		spec.JSONSchema = schema
	}

	if f.mcpURL != "" {
		token := f.mcpToken
		if token == "" {
			token = os.Getenv("CODETYPER_MCP_TOKEN")
		}

		relay.Attach(spec, strings.TrimSuffix(f.mcpURL, relay.Path), token)
	}

	return spec, nil
}

// stepExec picks the host or a project container to run the agent in.
func (a *app) stepExec(ctx context.Context, f *stepFlags, ws *workspace) (agent.Exec, error) {
	switch f.execMode {
	case execHost:
		return agent.HostExec, nil
	case execPodman:
		return a.containerExec(ctx, f, ws)
	default:
		return nil, fmt.Errorf("%w: %q", ErrBadExecMode, f.execMode)
	}
}

func (a *app) containerExec(ctx context.Context, f *stepFlags, ws *workspace) (agent.Exec, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolving home dir: %w", err)
	}

	mounter := &typer.Mounter{Home: home, ReposDir: a.cfg.ReposDir, SSHKey: a.cfg.Git.SSHKey, KnownHosts: a.cfg.Git.KnownHosts}

	var mounts []typer.Mount

	if ws.repo != "" {
		res, err := mounter.Resolve(ctx, []typer.MountSet{typer.MountRepo, typer.MountDocs}, ws.repo)
		if err != nil {
			return nil, fmt.Errorf("resolving mounts: %w", err)
		}

		mounts = res.Mounts
	} else {
		mounts = mounter.Plain(ws.dir)
	}

	image := f.image
	if image == "" {
		image = typer.DevImage(firstNonEmpty(ws.repo, filepath.Base(ws.dir)))
	}

	if err := typer.CheckImage(ctx, image, firstNonEmpty(ws.repo, filepath.Base(ws.dir))); err != nil {
		return nil, fmt.Errorf("checking image: %w", err)
	}

	c := &typer.Container{
		Image:  image,
		Name:   "codetyper-step-" + shortID(store.NewID()),
		Labels: []string{"codetyper.step=1"},
		Mounts: mounts,
	}

	return c.Exec, nil
}

func readPrompt(f *stepFlags) (string, error) {
	if f.promptFile != "" {
		data, err := os.ReadFile(filepath.Clean(f.promptFile))
		if err != nil {
			return "", fmt.Errorf("reading --prompt-file: %w", err)
		}

		return string(data), nil
	}

	if f.prompt == "" {
		return "", ErrNoPrompt
	}

	return f.prompt, nil
}

// recordStepStart creates the one-step run and its step row.
func recordStepStart(ctx context.Context, s *store.Store, spec *agent.Spec, repo string) (*store.Run, *store.Step, error) {
	title, _, _ := strings.Cut(strings.TrimSpace(spec.Prompt), "\n")

	r := &store.Run{
		ID:        store.NewID(),
		Status:    store.RunRunning,
		Workflow:  "step",
		Repo:      repo,
		Worktree:  spec.WorkDir,
		BudgetUSD: spec.BudgetUSD,
		Task:      task.Task{Workflow: "step", Repo: repo, Title: title, Body: spec.Prompt},
	}

	if err := s.CreateRun(ctx, r); err != nil {
		return nil, nil, fmt.Errorf("recording run: %w", err)
	}

	if err := s.UpdateRunStatus(ctx, r.ID, store.RunRunning, ""); err != nil {
		return nil, nil, fmt.Errorf("starting run: %w", err)
	}

	st := &store.Step{
		ID:        store.NewID(),
		RunID:     r.ID,
		Name:      "step",
		Kind:      store.StepAgent,
		SessionID: spec.SessionID,
		InputJSON: newStepInput(spec),
	}

	if err := s.CreateStep(ctx, st); err != nil {
		return nil, nil, fmt.Errorf("recording step: %w", err)
	}

	return r, st, nil
}

// runRecorded runs one turn while draining its events into the store, and
// returns once both the turn and the recorder are done.
func runRecorded(ctx context.Context, s *store.Store, runID, stepID string, raw bool, cmd *cobra.Command,
	turn func(chan<- agent.Event) (*agent.Turn, error),
) (*agent.Turn, error) {
	events := make(chan agent.Event, eventBuffer)
	done := make(chan struct{})

	go func() {
		defer close(done)

		// Events keep arriving after a cancellation (the agent's final
		// result, the exit), so recording must outlive ctx.
		recordEvents(context.WithoutCancel(ctx), s, runID, stepID, events, raw, cmd.OutOrStdout(), cmd.ErrOrStderr())
	}()

	t, err := turn(events)

	close(events)
	<-done

	return t, err
}

// recordEvents drains events into the store until the channel closes.
func recordEvents(ctx context.Context, s *store.Store, runID, stepID string, events <-chan agent.Event, raw bool, stdout, stderr io.Writer) {
	for ev := range events {
		if err := s.AppendEvent(ctx, &store.Event{RunID: runID, StepID: stepID, TS: ev.Time, Kind: string(ev.Kind), Payload: ev.Payload}); err != nil {
			slog.WarnContext(ctx, "recording event", "error", err)
		}

		if !raw {
			continue
		}

		switch ev.Kind {
		case agent.EventStream, agent.EventStdout:
			fmt.Fprintln(stdout, ev.Payload)
		case agent.EventStderr:
			fmt.Fprintln(stderr, ev.Payload)
		case agent.EventExit:
			fmt.Fprintln(stderr, "exit", ev.Payload)
		}
	}
}

// recordStepEnd writes the turn's metrics onto the step and closes the run.
// On a resumed session the reported cost is the session's running total, so
// only the increase over earlier attempts is charged to this step.
func recordStepEnd(ctx context.Context, s *store.Store, r *store.Run, st *store.Step, turn *agent.Turn, runErr error, resumed bool) error {
	now := time.Now()
	st.FinishedAt = &now
	st.Status = store.StepFailed
	runStatus := store.RunFailed
	errMsg := ""

	if runErr != nil {
		errMsg = runErr.Error()
	}

	if turn != nil {
		if err := chargeTurn(ctx, s, st, turn, resumed); err != nil {
			return err
		}

		if turn.Succeeded() {
			st.Status = store.StepSucceeded
			runStatus = store.RunSucceeded
		} else if errMsg == "" {
			errMsg = turn.Subtype + ": " + turn.ResultText
		}
	}

	st.Error = errMsg

	if err := s.UpdateStep(ctx, st); err != nil {
		return fmt.Errorf("recording step result: %w", err)
	}

	if err := s.AddRunCost(ctx, r.ID, st.CostUSD); err != nil {
		return fmt.Errorf("recording run cost: %w", err)
	}

	if err := s.UpdateRunStatus(ctx, r.ID, runStatus, errMsg); err != nil {
		return fmt.Errorf("finishing run: %w", err)
	}

	return nil
}

// chargeTurn copies the turn onto the step, charging a resumed session only
// the increase over its earlier attempts.
func chargeTurn(ctx context.Context, s *store.Store, st *store.Step, turn *agent.Turn, resumed bool) error {
	applyTurn(st, turn)

	if !resumed {
		return nil
	}

	prior, err := s.SessionCost(ctx, st.SessionID, st.ID)
	if err != nil {
		return fmt.Errorf("reading session cost: %w", err)
	}

	st.CostUSD = max(0, turn.CostUSD-prior)

	return nil
}

// applyTurn copies a turn's metrics onto a step.
func applyTurn(st *store.Step, turn *agent.Turn) {
	st.SessionID = firstNonEmpty(turn.SessionID, st.SessionID)
	st.Subtype = turn.Subtype
	st.CostUSD = turn.CostUSD
	st.InputTokens = turn.Usage.InputTokens
	st.OutputTokens = turn.Usage.OutputTokens
	st.CacheReadTokens = turn.Usage.CacheReadTokens
	st.CacheWriteTokens = turn.Usage.CacheWriteTokens
	st.NumTurns = turn.NumTurns
	st.DurationMS = turn.DurationMS

	if len(turn.StructuredOutput) > 0 {
		st.OutputJSON = turn.StructuredOutput
	} else if turn.ResultText != "" {
		st.OutputJSON = jsonString(turn.ResultText)
	}
}

func printTurn(w io.Writer, st *store.Step, turn *agent.Turn) error {
	fmt.Fprintf(w, "session   %s\n", turn.SessionID)
	fmt.Fprintf(w, "subtype   %s (exit %d)\n", turn.Subtype, turn.ExitCode)
	fmt.Fprintf(w, "cost      $%.4f  turns %d  duration %s (api %s)\n",
		turn.CostUSD, turn.NumTurns, time.Duration(turn.DurationMS)*time.Millisecond, time.Duration(turn.DurationAPIMS)*time.Millisecond)
	fmt.Fprintf(w, "tokens    in %d  out %d  cache read %d  cache write %d\n",
		turn.Usage.InputTokens, turn.Usage.OutputTokens, turn.Usage.CacheReadTokens, turn.Usage.CacheWriteTokens)

	for model, mu := range turn.ModelUsage {
		fmt.Fprintf(w, "model     %s  $%.4f\n", model, mu.CostUSD)
	}

	for _, d := range turn.Denials {
		fmt.Fprintf(w, "denied    %s %s\n", d.ToolName, d.ToolInput)
	}

	if len(turn.StructuredOutput) > 0 {
		fmt.Fprintf(w, "output    %s\n", turn.StructuredOutput)
	} else {
		fmt.Fprintf(w, "result    %s\n", truncate(strings.ReplaceAll(turn.ResultText, "\n", " "), resultPreview))
	}

	if _, err := fmt.Fprintf(w, "step      %s (run %s)\n", st.ID, shortID(st.RunID)); err != nil {
		return fmt.Errorf("writing summary: %w", err)
	}

	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}

	return ""
}

func firstPositive(values ...float64) float64 {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}

	return 0
}

func firstPositiveInt(values ...int) int {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}

	return 0
}
