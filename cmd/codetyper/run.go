package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
)

// ErrNoTask is returned when neither a task file nor a positional path is given.
var ErrNoTask = errors.New("a task file is required: codetyper run task.yaml")

type runFlags struct {
	taskFile string
	workflow string
	execMode string
	now      bool
}

func (a *app) newRunCmd() *cobra.Command {
	f := &runFlags{}

	cmd := &cobra.Command{
		Use:   "run [task.yaml]",
		Short: "Submit a task as a new run",
		Long: `Reads a task file (YAML or JSON), validates it and records a queued run.
The task names the workflow; --workflow overrides it, which is how one task
is run under two workflows.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				f.taskFile = args[0]
			}

			if f.taskFile == "" {
				return ErrNoTask
			}

			return a.submitRun(cmd, f)
		},
	}

	cmd.Flags().StringVarP(&f.taskFile, "task", "t", "", "task file (YAML or JSON)")
	cmd.Flags().StringVarP(&f.workflow, "workflow", "w", "", "override the workflow named in the task")
	cmd.Flags().BoolVar(&f.now, "now", false, "execute the run in this process instead of leaving it queued")
	cmd.Flags().StringVar(&f.execMode, "exec", execPodman, "with --now: where steps run, podman or host")

	return cmd
}

func (a *app) submitRun(cmd *cobra.Command, f *runFlags) error {
	ctx := cmd.Context()

	tk, err := task.Load(ctx, f.taskFile)
	if err != nil {
		return fmt.Errorf("loading task: %w", err)
	}

	if f.workflow != "" {
		tk.Workflow = f.workflow
	}

	r := newRun(ctx, tk, a.cfg.Defaults.BudgetUSD, a.cfg.Caps.BudgetUSD)

	s, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	defer closeStore(ctx, s)

	if err := s.CreateRun(ctx, r); err != nil {
		return fmt.Errorf("recording run: %w", err)
	}

	slog.InfoContext(ctx, "run queued", "run_id", r.ID, "workflow", r.Workflow, "repo", r.Repo, "branch", r.Branch)

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), r.ID); err != nil {
		return fmt.Errorf("writing run id: %w", err)
	}

	if !f.now {
		return nil
	}

	return a.executeNow(ctx, cmd.OutOrStdout(), s, r.ID, f.execMode)
}

// executeNow runs a queued run in this process and prints its outcome.
func (a *app) executeNow(ctx context.Context, out io.Writer, s *store.Store, runID, execMode string) error {
	runner, stop, err := a.newRunner(ctx, s, execMode)
	if err != nil {
		return err
	}
	defer stop()

	if errRun := runner.Run(ctx, runID); errRun != nil {
		return fmt.Errorf("run %s: %w", shortID(runID), errRun)
	}

	final, err := s.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("reading run: %w", err)
	}

	if _, err := fmt.Fprintf(out, "%s %s $%.3f %s\n", shortID(final.ID), final.Status, final.CostUSD, final.Worktree); err != nil {
		return fmt.Errorf("writing summary: %w", err)
	}

	return nil
}

// newRun builds the queued run for a task: a fresh id, the default branch
// name, and a budget resolved from the task's limit, the factory default and
// the factory cap.
func newRun(ctx context.Context, tk *task.Task, defaultBudget, capBudget float64) *store.Run {
	id := store.NewID()
	tk.ApplyDefaults(ctx, id)

	budget := tk.Limits.BudgetUSD
	if budget == 0 {
		budget = defaultBudget
	}

	budget = min(budget, capBudget)

	return &store.Run{
		ID:        id,
		CreatedAt: time.Now(),
		Status:    store.RunQueued,
		Workflow:  tk.Workflow,
		Repo:      tk.Repo,
		Base:      tk.Base,
		Branch:    tk.Branch,
		Task:      *tk,
		BudgetUSD: budget,
	}
}
