// Package fake is an Agent for tests: it returns scripted turns and records
// the specs it was given, without starting any process.
package fake

import (
	"context"
	"errors"
	"sync"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
)

// ErrScriptExhausted is returned when Run is called more times than there
// are scripted turns.
var ErrScriptExhausted = errors.New("fake agent: no scripted turn left")

// Agent returns Turns in order, one per Run call.
type Agent struct {
	turns []Response
	specs []agent.Spec
	mu    sync.Mutex
	calls int
}

// Response is one scripted Run outcome. Hook, when set, runs before the
// turn is returned, standing in for whatever the real agent would have done
// meanwhile (a test uses it to open a question through the relay's store).
type Response struct {
	Err    error
	Turn   *agent.Turn
	Hook   func(ctx context.Context, spec *agent.Spec) error
	Events []agent.Event
}

// New returns an Agent that will answer successive Run calls with responses.
func New(responses ...Response) *Agent {
	return &Agent{turns: responses}
}

// Run records spec, emits the scripted events and returns the scripted turn.
func (a *Agent) Run(ctx context.Context, spec *agent.Spec, _ agent.Exec, events chan<- agent.Event) (*agent.Turn, error) {
	a.mu.Lock()
	a.specs = append(a.specs, *spec)
	i := a.calls
	a.calls++
	a.mu.Unlock()

	if i >= len(a.turns) {
		return nil, ErrScriptExhausted
	}

	resp := a.turns[i]

	for _, ev := range resp.Events {
		if ev.Time.IsZero() {
			ev.Time = time.Now()
		}

		select {
		case events <- ev:
		case <-ctx.Done():
			return nil, ctx.Err() //nolint:wrapcheck // the caller canceled; its own error is the clearest
		}
	}

	if resp.Hook != nil {
		if err := resp.Hook(ctx, spec); err != nil {
			return nil, err
		}
	}

	if resp.Err != nil {
		return nil, resp.Err
	}

	turn := *resp.Turn
	if turn.SessionID == "" {
		turn.SessionID = spec.SessionID
	}

	return &turn, nil
}

// Specs returns a copy of the specs passed to Run so far.
func (a *Agent) Specs() []agent.Spec {
	a.mu.Lock()
	defer a.mu.Unlock()

	out := make([]agent.Spec, len(a.specs))
	copy(out, a.specs)

	return out
}

// Calls returns how many times Run was called.
func (a *Agent) Calls() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.calls
}
