package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

// newRunner assembles a workflow.Runner from the configuration, with an
// in-process relay on an ephemeral loopback port. execMode is host or
// podman. The returned function stops the relay.
func (a *app) newRunner(ctx context.Context, s *store.Store, execMode string) (*workflow.Runner, func(), error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, fmt.Errorf("resolving home dir: %w", err)
	}

	execr, opts, err := a.executor(home, execMode)
	if err != nil {
		return nil, nil, err
	}

	ib := a.newInbox(s)

	served, err := serveRelay(ctx, ephemeralLoopback, ib, storeObserver(s))
	if err != nil {
		return nil, nil, err
	}

	runner := &workflow.Runner{
		Store:  s,
		Agent:  claudecode.New(opts),
		Loader: &workflow.Loader{Dir: a.cfg.WorkflowsDir},
		Repos:  &typer.Repos{Dir: a.cfg.ReposDir, RemoteTemplate: a.cfg.Git.Remote, SSHKey: a.cfg.Git.SSHKey},
		Exec:   execr,
		Relay:  &workflow.RelayServer{Server: served.server, BaseURL: served.baseURL},
		Inbox:  ib,
		Env:    typer.AgentEnv(ctx, a.cfg.Claude.Token, a.cfg.Questions.Wait),
		Levers: workflow.LeverPolicy{
			Defaults: workflow.Levers{Model: a.cfg.Defaults.Model, Effort: a.cfg.Defaults.Effort, BudgetUSD: a.cfg.Defaults.BudgetUSD, MaxTurns: a.cfg.Defaults.MaxTurns},
			Caps:     workflow.Levers{BudgetUSD: a.cfg.Caps.BudgetUSD, MaxTurns: a.cfg.Caps.MaxTurns},
		},
		DailyCapUSD: a.cfg.Caps.DailyUSD,
	}

	return runner, func() { served.stop(ctx) }, nil
}

// newInbox builds the question handler over the store.
func (a *app) newInbox(s *store.Store) *inbox.Inbox {
	return &inbox.Inbox{
		Store:    s,
		Notifier: inbox.LogNotifier{},
		Wait:     a.cfg.Questions.Wait,
		Timeout:  a.cfg.Questions.Timeout,
		InboxURL: "http://" + a.cfg.API.Bind + "/inbox",
	}
}

// executor picks where steps run and how the host agent is configured.
func (a *app) executor(home, execMode string) (workflow.Executor, claudecode.Options, error) { //nolint:ireturn // the runner takes the interface
	var opts claudecode.Options

	switch execMode {
	case execHost:
		if settings := filepath.Join(home, ".claude", "settings.codetyper.json"); fileExists(settings) {
			opts.SettingsFile = settings
		}

		return workflow.Host{}, opts, nil
	case execPodman:
		mounter := &typer.Mounter{Home: home, ReposDir: a.cfg.ReposDir, SSHKey: a.cfg.Git.SSHKey, KnownHosts: a.cfg.Git.KnownHosts}

		return &workflow.Containers{Mounter: mounter}, opts, nil
	default:
		return nil, opts, fmt.Errorf("%w: %q", ErrBadExecMode, execMode)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}
