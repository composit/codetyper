package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

// newRunner assembles a workflow.Runner from the configuration. execMode is
// host or podman.
func (a *app) newRunner(ctx context.Context, s *store.Store, execMode string) (*workflow.Runner, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolving home dir: %w", err)
	}

	var (
		execr workflow.Executor
		opts  claudecode.Options
	)

	switch execMode {
	case execHost:
		execr = workflow.Host{}

		if settings := filepath.Join(home, ".claude", "settings.codetyper.json"); fileExists(settings) {
			opts.SettingsFile = settings
		}
	case execPodman:
		execr = &workflow.Containers{Mounter: &typer.Mounter{
			Home: home, ReposDir: a.cfg.ReposDir, SSHKey: a.cfg.Git.SSHKey, KnownHosts: a.cfg.Git.KnownHosts,
		}}
	default:
		return nil, fmt.Errorf("%w: %q", ErrBadExecMode, execMode)
	}

	return &workflow.Runner{
		Store:  s,
		Agent:  claudecode.New(opts),
		Loader: &workflow.Loader{Dir: a.cfg.WorkflowsDir},
		Repos:  &typer.Repos{Dir: a.cfg.ReposDir, RemoteTemplate: a.cfg.Git.Remote, SSHKey: a.cfg.Git.SSHKey},
		Exec:   execr,
		Env:    typer.AgentEnv(ctx, a.cfg.Claude.Token, a.cfg.Questions.Wait),
		Levers: workflow.LeverPolicy{
			Defaults: workflow.Levers{Model: a.cfg.Defaults.Model, Effort: a.cfg.Defaults.Effort, BudgetUSD: a.cfg.Defaults.BudgetUSD, MaxTurns: a.cfg.Defaults.MaxTurns},
			Caps:     workflow.Levers{BudgetUSD: a.cfg.Caps.BudgetUSD, MaxTurns: a.cfg.Caps.MaxTurns},
		},
		DailyCapUSD: a.cfg.Caps.DailyUSD,
	}, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}
