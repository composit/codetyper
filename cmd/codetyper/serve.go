package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/api"
	"git.sr.ht/~mr_mattr/codetyper/internal/daemon"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

const apiShutdownTimeout = 10 * time.Second

type serveFlags struct {
	execMode string
}

func (a *app) newServeCmd() *cobra.Command {
	f := &serveFlags{}

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the factory daemon: scheduler, question relay and HTTP API",
		Long: `Executes queued runs with bounded concurrency, resumes parked runs when
their questions are answered, recovers runs a previous daemon left mid-way,
expires stale questions, and notifies on every terminal state. The relay
listens on relay.bind for agents; the API and inbox page on api.bind.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.serve(cmd.Context(), f)
		},
	}

	cmd.Flags().StringVar(&f.execMode, "exec", execPodman, "where steps run, podman or host")

	return cmd
}

func (a *app) serve(ctx context.Context, f *serveFlags) error {
	s, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	defer closeStore(ctx, s)

	ib := a.newInbox(s)

	relayed, err := serveRelay(ctx, a.cfg.Relay.Bind, ib, storeObserver(s))
	if err != nil {
		return err
	}
	defer relayed.stop(ctx)

	runner, err := a.buildRunner(ctx, s, f.execMode, ib, &workflow.RelayServer{Server: relayed.server, BaseURL: relayed.baseURL})
	if err != nil {
		return err
	}

	sched := &daemon.Scheduler{
		Store:            s,
		Runner:           runner,
		Notifier:         ib.Notifier,
		InboxURL:         a.cfg.APIURL() + "/inbox",
		DefaultBudgetUSD: a.cfg.Defaults.BudgetUSD,
		CapBudgetUSD:     a.cfg.Caps.BudgetUSD,
		Poll:             a.cfg.Serve.Poll,
		MaxRuns:          a.cfg.Serve.MaxRuns,
	}

	stopAPI, err := a.serveAPI(ctx, &api.Server{Store: s, Loader: runner.Loader, Submitter: sched, Token: a.cfg.API.Token})
	if err != nil {
		return err
	}
	defer stopAPI()

	slog.InfoContext(ctx, "scheduler running", "exec", f.execMode, "max_runs", sched.MaxRuns, "poll", sched.Poll)

	if err := sched.Run(ctx); !errors.Is(err, context.Canceled) {
		return fmt.Errorf("scheduler: %w", err)
	}

	slog.InfoContext(ctx, "daemon stopped")

	return nil
}

// serveAPI starts the HTTP API and returns a function that stops it.
func (a *app) serveAPI(ctx context.Context, apiSrv *api.Server) (func(), error) {
	lc := net.ListenConfig{}

	lis, err := lc.Listen(ctx, "tcp", a.cfg.API.Bind)
	if err != nil {
		return nil, fmt.Errorf("listening for the API on %s: %w", a.cfg.API.Bind, err)
	}

	httpSrv := &http.Server{Handler: apiSrv.Handler(), ReadHeaderTimeout: relayReadHeaderTimeout}

	if a.cfg.API.Token == "" {
		slog.WarnContext(ctx, "api.token is empty: the API accepts anyone who can reach it", "bind", a.cfg.API.Bind)
	}

	go func() {
		slog.InfoContext(ctx, "api listening", "url", a.cfg.APIURL(), "inbox", a.cfg.APIURL()+"/inbox")

		if err := httpSrv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.ErrorContext(ctx, "api server", "error", err)
		}
	}()

	return func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiShutdownTimeout)
		defer cancel()

		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			slog.WarnContext(ctx, "stopping api", "error", err)
		}
	}, nil
}
