package fake_test

import (
	"errors"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/fake"
)

func TestFakeAgentScript(t *testing.T) {
	t.Parallel()

	a := fake.New(
		fake.Response{Turn: &agent.Turn{Subtype: "success", CostUSD: 0.5}, Events: []agent.Event{{Kind: agent.EventStream, Payload: `{"type":"result"}`}}},
		fake.Response{Err: agent.ErrNoResult},
	)

	events := make(chan agent.Event, 10)
	spec := &agent.Spec{SessionID: "s1", Prompt: "hi"}

	turn, err := a.Run(t.Context(), spec, nil, events)
	if err != nil || turn == nil {
		t.Fatalf("Run: %v (turn %v)", err, turn)
	}

	if turn.SessionID != "s1" || turn.CostUSD != 0.5 || !turn.Succeeded() {
		t.Errorf("turn = %+v", turn)
	}

	if len(events) != 1 {
		t.Errorf("events = %d, want 1", len(events))
	}

	if _, err := a.Run(t.Context(), spec, nil, events); !errors.Is(err, agent.ErrNoResult) {
		t.Errorf("second Run = %v, want ErrNoResult", err)
	}
}

func TestFakeAgentExhaustedAndRecords(t *testing.T) {
	t.Parallel()

	a := fake.New()
	spec := &agent.Spec{SessionID: "s1", Prompt: "hi"}

	if _, err := a.Run(t.Context(), spec, nil, make(chan agent.Event, 1)); !errors.Is(err, fake.ErrScriptExhausted) {
		t.Errorf("Run = %v, want ErrScriptExhausted", err)
	}

	if a.Calls() != 1 || len(a.Specs()) != 1 || a.Specs()[0].Prompt != "hi" {
		t.Errorf("calls = %d, specs = %+v", a.Calls(), a.Specs())
	}
}
