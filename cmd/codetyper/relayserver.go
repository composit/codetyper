package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

const (
	relayReadHeaderTimeout = 10 * time.Second
	relayShutdownTimeout   = 5 * time.Second
	// ephemeralLoopback lets the kernel pick a port; the agent reaches it over
	// the host network.
	ephemeralLoopback = "127.0.0.1:0"
)

// relayHTTP is a relay served over loopback for the lifetime of a process.
type relayHTTP struct {
	server  *relay.Server
	http    *http.Server
	baseURL string
}

// serveRelay starts a relay with the given handler on bind.
func serveRelay(ctx context.Context, bind string, h relay.Handler, observe relay.Observer) (*relayHTTP, error) {
	srv := relay.New(h, observe)

	lc := net.ListenConfig{}

	lis, err := lc.Listen(ctx, "tcp", bind)
	if err != nil {
		return nil, fmt.Errorf("listening for relay on %s: %w", bind, err)
	}

	r := &relayHTTP{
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

func (r *relayHTTP) stop(ctx context.Context) {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayShutdownTimeout)
	defer cancel()

	if err := r.http.Shutdown(shutdownCtx); err != nil {
		slog.WarnContext(ctx, "stopping relay", "error", err)
	}
}

// storeObserver records relay events on the run.
func storeObserver(s *store.Store) relay.Observer {
	return func(ctx context.Context, runID, kind, payload string) {
		slog.InfoContext(ctx, "relay", "kind", kind, "payload", truncate(payload, resultPreview))

		st, err := s.LastStep(ctx, runID)
		stepID := ""

		if err == nil {
			stepID = st.ID
		}

		if err := s.AppendEvent(ctx, &store.Event{RunID: runID, StepID: stepID, Kind: kind, Payload: payload}); err != nil {
			slog.WarnContext(ctx, "recording relay event", "error", err)
		}
	}
}
