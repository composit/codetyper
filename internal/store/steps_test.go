package store_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

func newStep(runID string, idx int, name string, kind store.StepKind) *store.Step {
	return &store.Step{
		ID:        store.NewID(),
		RunID:     runID,
		Idx:       idx,
		Name:      name,
		Kind:      kind,
		InputJSON: json.RawMessage(`{"model":"opus"}`),
	}
}

func mustCreateStep(t *testing.T, s *store.Store, st *store.Step) {
	t.Helper()

	if err := s.CreateStep(t.Context(), st); err != nil {
		t.Fatalf("CreateStep: %v", err)
	}
}

func mustGetStep(t *testing.T, s *store.Store, id string) *store.Step {
	t.Helper()

	st, err := s.GetStep(t.Context(), id)
	if err != nil {
		t.Fatalf("GetStep: %v", err)
	}

	return st
}

func runWithStep(t *testing.T) (*store.Store, *store.Step) {
	t.Helper()

	s := open(t)
	r := newRun(t, "x")
	mustCreate(t, s, r)

	st := newStep(r.ID, 0, "implement", store.StepAgent)
	mustCreateStep(t, s, st)

	return s, st
}

func TestCreateStepDefaults(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)

	got := mustGetStep(t, s, st.ID)
	if got.Status != store.StepRunning || got.Attempt != 1 || got.FinishedAt != nil || string(got.InputJSON) != `{"model":"opus"}` {
		t.Errorf("new step = %+v", got)
	}
}

func TestUpdateStepRoundTrip(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)
	now := time.Now().Round(0)

	want := *st
	want.Status = store.StepSucceeded
	want.FinishedAt = &now
	want.OutputJSON = json.RawMessage(`{"summary":"done"}`)
	want.SessionID = "sess-1"
	want.CostUSD = 1.5
	want.InputTokens, want.OutputTokens, want.CacheReadTokens, want.CacheWriteTokens = 10, 20, 30, 40
	want.NumTurns = 7
	want.DurationMS = 1234
	want.Subtype = "success"
	want.Error = "none"

	if err := s.UpdateStep(t.Context(), &want); err != nil {
		t.Fatalf("UpdateStep: %v", err)
	}

	got := mustGetStep(t, s, st.ID)

	// Timestamps round-trip through RFC3339Nano text in UTC.
	if !got.FinishedAt.Equal(*want.FinishedAt) || !got.StartedAt.Equal(want.StartedAt) {
		t.Errorf("times = %v/%v, want %v/%v", got.StartedAt, got.FinishedAt, want.StartedAt, want.FinishedAt)
	}

	got.StartedAt, got.FinishedAt = want.StartedAt, want.FinishedAt

	if string(got.InputJSON) != string(want.InputJSON) || string(got.OutputJSON) != string(want.OutputJSON) {
		t.Errorf("json = %s/%s", got.InputJSON, got.OutputJSON)
	}

	got.InputJSON, got.OutputJSON = want.InputJSON, want.OutputJSON

	if !reflect.DeepEqual(*got, want) {
		t.Errorf("step round trip =\n%+v\nwant\n%+v", *got, want)
	}
}

func seedSteps(t *testing.T) (*store.Store, string, []*store.Step) {
	t.Helper()

	s := open(t)
	r := newRun(t, "x")
	mustCreate(t, s, r)

	first := newStep(r.ID, 0, "implement", store.StepAgent)
	first.CostUSD = 2
	mustCreateStep(t, s, first)

	retry := newStep(r.ID, 0, "implement", store.StepAgent)
	retry.Attempt = 2
	retry.CostUSD = 0.5
	mustCreateStep(t, s, retry)

	verify := newStep(r.ID, 1, "verify", store.StepCommand)
	mustCreateStep(t, s, verify)

	return s, r.ID, []*store.Step{first, retry, verify}
}

func TestListStepsAndLast(t *testing.T) {
	t.Parallel()

	s, runID, seeded := seedSteps(t)

	steps, err := s.ListSteps(t.Context(), runID)
	if err != nil {
		t.Fatalf("ListSteps: %v", err)
	}

	if len(steps) != 3 || steps[0].ID != seeded[0].ID || steps[1].ID != seeded[1].ID || steps[2].ID != seeded[2].ID {
		t.Errorf("ListSteps order wrong: %+v", steps)
	}

	last, err := s.LastStep(t.Context(), runID)
	if err != nil {
		t.Fatalf("LastStep: %v", err)
	}

	if last.ID != seeded[2].ID {
		t.Errorf("LastStep = %s, want verify", last.Name)
	}

	if _, err := s.LastStep(t.Context(), "no-such-run"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LastStep(missing) = %v, want ErrNotFound", err)
	}
}

func TestStepCosts(t *testing.T) {
	t.Parallel()

	s, runID, _ := seedSteps(t)

	cost, err := s.RunCost(t.Context(), runID)
	if err != nil {
		t.Fatalf("RunCost: %v", err)
	}

	if cost != 2.5 {
		t.Errorf("RunCost = %v, want 2.5", cost)
	}

	since, err := s.CostSince(t.Context(), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("CostSince: %v", err)
	}

	if since != 2.5 {
		t.Errorf("CostSince = %v, want 2.5", since)
	}

	future, err := s.CostSince(t.Context(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("CostSince(future): %v", err)
	}

	if future != 0 {
		t.Errorf("CostSince(future) = %v, want 0", future)
	}
}

func TestStepUniquePerAttempt(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)

	if err := s.CreateStep(t.Context(), newStep(st.RunID, 0, "implement", store.StepAgent)); err == nil {
		t.Error("CreateStep with duplicate (run, idx, attempt): want error")
	}
}

func seedEvents(t *testing.T) (*store.Store, *store.Step, []int64) {
	t.Helper()

	s, st := runWithStep(t)
	ids := make([]int64, 0, 3)

	for i, payload := range []string{`{"type":"system"}`, `{"type":"assistant"}`, `{"type":"result"}`} {
		ev := &store.Event{RunID: st.RunID, Kind: "stream", Payload: payload}
		if i > 0 {
			ev.StepID = st.ID
		}

		if err := s.AppendEvent(t.Context(), ev); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}

		ids = append(ids, ev.ID)
	}

	return s, st, ids
}

func TestEventsRoundTrip(t *testing.T) {
	t.Parallel()

	s, st, ids := seedEvents(t)

	all, err := s.ListEvents(t.Context(), st.RunID, 0, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}

	if len(all) != 3 || all[0].ID != ids[0] || all[0].StepID != "" || all[1].StepID != st.ID || all[2].Payload != `{"type":"result"}` {
		t.Errorf("ListEvents = %+v", all)
	}
}

func TestEventsTail(t *testing.T) {
	t.Parallel()

	s, st, ids := seedEvents(t)

	tail, err := s.ListEvents(t.Context(), st.RunID, ids[0], 1)
	if err != nil {
		t.Fatalf("ListEvents tail: %v", err)
	}

	if len(tail) != 1 || tail[0].ID != ids[1] {
		t.Errorf("ListEvents(after first, limit 1) = %+v", tail)
	}
}
