package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

const (
	relayReadHeaderTimeout = 10 * time.Second
	relayShutdownTimeout   = 5 * time.Second
)

// stepRelay is the in-process relay `codetyper step --relay` offers the
// agent, with a scripted handler so the protocol can be observed without the
// daemon.
type stepRelay struct {
	handler *relay.Scripted
	server  *relay.Server
	http    *http.Server
	baseURL string
}

// startStepRelay listens on an ephemeral loopback port and records every
// relay event on the run.
func startStepRelay(ctx context.Context, s *store.Store, runID, stepID string, f *stepFlags) (*stepRelay, error) {
	handler := &relay.Scripted{
		AskAnswer:   f.relayAskAnswer,
		AskDelay:    f.relayAskDelay,
		Deny:        f.relayDeny,
		DenyMessage: "the factory does not allow this; report what you could not do and continue",
	}

	observe := func(ctx context.Context, _ string, kind, payload string) {
		slog.InfoContext(ctx, "relay", "kind", kind, "payload", truncate(payload, resultPreview))

		if err := s.AppendEvent(ctx, &store.Event{RunID: runID, StepID: stepID, Kind: kind, Payload: payload}); err != nil {
			slog.WarnContext(ctx, "recording relay event", "error", err)
		}
	}

	srv := relay.New(handler, observe)

	lc := net.ListenConfig{}

	lis, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listening for relay: %w", err)
	}

	r := &stepRelay{
		handler: handler,
		server:  srv,
		http:    &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: relayReadHeaderTimeout},
		baseURL: "http://" + lis.Addr().String(),
	}

	go func() {
		if err := r.http.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.ErrorContext(ctx, "relay server", "error", err)
		}
	}()

	slog.InfoContext(ctx, "relay listening", "url", r.baseURL+relay.Path)

	return r, nil
}

// maybeStartRelay starts a relay and points spec at it when --relay is set.
func maybeStartRelay(ctx context.Context, s *store.Store, runID, stepID string, f *stepFlags, spec *agent.Spec) (*stepRelay, error) {
	if !f.relay {
		return nil, nil //nolint:nilnil // no relay requested is not an error
	}

	rl, err := startStepRelay(ctx, s, runID, stepID, f)
	if err != nil {
		return nil, err
	}

	if err := rl.attach(ctx, spec, runID); err != nil {
		rl.stop(ctx)

		return nil, err
	}

	return rl, nil
}

// attach points spec at the relay for runID.
func (r *stepRelay) attach(ctx context.Context, spec *agent.Spec, runID string) error {
	token, err := r.server.Register(ctx, runID)
	if err != nil {
		return fmt.Errorf("registering run with relay: %w", err)
	}

	spec.MCP = []agent.MCPServer{relay.Config(r.baseURL, token)}
	spec.PermissionTool = relay.PermissionToolName

	return nil
}

func (r *stepRelay) stop(ctx context.Context) {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayShutdownTimeout)
	defer cancel()

	if err := r.http.Shutdown(shutdownCtx); err != nil {
		slog.WarnContext(ctx, "stopping relay", "error", err)
	}
}

func (r *stepRelay) report(w io.Writer) {
	for _, p := range r.handler.Permissions() {
		fmt.Fprintf(w, "permission asked  %s\n", p.Raw)
	}

	for _, a := range r.handler.Asks() {
		fmt.Fprintf(w, "question asked    %q options=%v context=%q\n", a.Question, a.Options, a.Context)
	}
}
