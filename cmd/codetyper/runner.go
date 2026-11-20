package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
	"git.sr.ht/~mr_mattr/codetyper/internal/api"
	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/notify"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

// newRunner assembles a workflow.Runner for an in-process run, with its own
// relay on an ephemeral loopback port. execMode is host or podman. The
// returned function stops the relay.
func (a *app) newRunner(ctx context.Context, s *store.Store, execMode string) (*workflow.Runner, func(), error) {
	ib := a.newInbox(s)

	served, err := serveRelay(ctx, ephemeralLoopback, ib, storeObserver(s))
	if err != nil {
		return nil, nil, err
	}

	runner, err := a.buildRunner(ctx, s, execMode, ib, &workflow.RelayServer{Server: served.server, BaseURL: served.baseURL})
	if err != nil {
		served.stop(ctx)

		return nil, nil, err
	}

	return runner, func() { served.stop(ctx) }, nil
}

// buildRunner assembles a workflow.Runner from the configuration around an
// existing inbox and relay.
func (a *app) buildRunner(ctx context.Context, s *store.Store, execMode string, ib *inbox.Inbox, rl workflow.Relayer) (*workflow.Runner, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolving home dir: %w", err)
	}

	execr, opts, err := a.executor(home, execMode)
	if err != nil {
		return nil, err
	}

	return &workflow.Runner{
		Store:  s,
		Agent:  claudecode.New(opts),
		Loader: &workflow.Loader{Dir: a.cfg.WorkflowsDir},
		Repos:  &typer.Repos{Dir: a.cfg.ReposDir, RemoteTemplate: a.cfg.Git.Remote, SSHKey: a.cfg.Git.SSHKey},
		Exec:   execr,
		Relay:  rl,
		Inbox:  ib,
		Env:    typer.AgentEnv(ctx, a.cfg.Claude.Token, a.cfg.Questions.Wait),
		Levers: workflow.LeverPolicy{
			Defaults: workflow.Levers{Model: a.cfg.Defaults.Model, Effort: a.cfg.Defaults.Effort, BudgetUSD: a.cfg.Defaults.BudgetUSD, MaxTurns: a.cfg.Defaults.MaxTurns},
			Caps:     workflow.Levers{BudgetUSD: a.cfg.Caps.BudgetUSD, MaxTurns: a.cfg.Caps.MaxTurns},
		},
		DailyCapUSD: a.cfg.Caps.DailyUSD,
	}, nil
}

// newInbox builds the question handler over the store, notifying through
// ntfy when a topic is configured and the log otherwise.
func (a *app) newInbox(s *store.Store) *inbox.Inbox {
	var notifier inbox.Notifier = inbox.LogNotifier{}

	if a.cfg.Ntfy.Topic != "" {
		notifier = &notify.Ntfy{URL: a.cfg.Ntfy.URL, Topic: a.cfg.Ntfy.Topic, Token: a.cfg.Ntfy.Token}
	}

	return &inbox.Inbox{
		Store:    s,
		Notifier: notifier,
		Wait:     a.cfg.Questions.Wait,
		Timeout:  a.cfg.Questions.Timeout,
		InboxURL: a.cfg.APIURL() + "/inbox",
	}
}

// client talks to the daemon's API.
func (a *app) client() *api.Client {
	return &api.Client{BaseURL: "http://" + a.cfg.API.Bind, Token: a.cfg.API.Token}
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
