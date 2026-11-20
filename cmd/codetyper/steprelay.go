package main

import (
	"context"
	"fmt"
	"io"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// stepRelay is the in-process relay `codetyper step --relay` offers the
// agent, with a scripted handler so the protocol can be observed without the
// daemon.
type stepRelay struct {
	handler *relay.Scripted
	http    *relayHTTP
}

// maybeStartRelay starts a relay and points spec at it when --relay is set.
func maybeStartRelay(ctx context.Context, s *store.Store, runID string, f *stepFlags, spec *agent.Spec) (*stepRelay, error) {
	if !f.relay {
		return nil, nil //nolint:nilnil // no relay requested is not an error
	}

	handler := &relay.Scripted{
		AskAnswer:   f.relayAskAnswer,
		AskDelay:    f.relayAskDelay,
		Allow:       f.relayAllow,
		DenyMessage: "the factory does not allow this; report what you could not do and continue",
	}

	served, err := serveRelay(ctx, ephemeralLoopback, handler, storeObserver(s))
	if err != nil {
		return nil, err
	}

	rl := &stepRelay{handler: handler, http: served}

	token, err := served.server.Register(ctx, runID)
	if err != nil {
		rl.stop(ctx)

		return nil, fmt.Errorf("registering run with relay: %w", err)
	}

	relay.Attach(spec, served.baseURL, token)

	return rl, nil
}

func (r *stepRelay) stop(ctx context.Context) {
	r.http.stop(ctx)
}

func (r *stepRelay) report(w io.Writer) {
	for _, p := range r.handler.Permissions() {
		fmt.Fprintf(w, "permission asked  %s\n", p.Raw)
	}

	for _, a := range r.handler.Asks() {
		fmt.Fprintf(w, "question asked    %q options=%v context=%q\n", a.Question, a.Options, a.Context)
	}
}
