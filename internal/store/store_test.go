package store_test

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
)

func open(t *testing.T) *store.Store {
	t.Helper()

	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "state", "codetyper.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	return s
}

func newRun(t *testing.T, title string) *store.Run {
	t.Helper()

	tk := task.Task{Workflow: "implement-spec", Repo: "example", Title: title, Body: "body"}
	id := store.NewID()
	tk.ApplyDefaults(t.Context(), id)

	return &store.Run{
		ID:        id,
		Workflow:  tk.Workflow,
		Repo:      tk.Repo,
		Base:      tk.Base,
		Branch:    tk.Branch,
		Task:      tk,
		BudgetUSD: 8,
	}
}

func mustCreate(t *testing.T, s *store.Store, r *store.Run) {
	t.Helper()

	if err := s.CreateRun(t.Context(), r); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
}

func mustGet(t *testing.T, s *store.Store, id string) *store.Run {
	t.Helper()

	r, err := s.GetRun(t.Context(), id)
	if err != nil {
		t.Fatalf("GetRun(%s): %v", id, err)
	}

	return r
}

func mustList(t *testing.T, s *store.Store, f store.RunFilter) []store.Run {
	t.Helper()

	runs, err := s.ListRuns(t.Context(), f)
	if err != nil {
		t.Fatalf("ListRuns(%+v): %v", f, err)
	}

	return runs
}

func mustUpdateStatus(t *testing.T, s *store.Store, id string, st store.RunStatus, msg string) {
	t.Helper()

	if err := s.UpdateRunStatus(t.Context(), id, st, msg); err != nil {
		t.Fatalf("UpdateRunStatus(%s, %s): %v", id, st, err)
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "codetyper.db")

	for range 2 {
		s, err := store.Open(t.Context(), path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
}

func TestCreateAndGetRun(t *testing.T) {
	t.Parallel()

	s := open(t)
	r := newRun(t, "Stop notes edits being lost")
	mustCreate(t, s, r)

	got := mustGet(t, s, r.ID)

	if got.Status != store.RunQueued {
		t.Errorf("status = %q, want queued", got.Status)
	}

	if got.Task.Title != r.Task.Title || got.Task.Body != "body" {
		t.Errorf("task round trip = %+v", got.Task)
	}

	if got.Branch != r.Branch || got.Base != "main" || got.BudgetUSD != 8 {
		t.Errorf("run round trip = %+v", got)
	}

	if got.StartedAt != nil || got.FinishedAt != nil || got.Experiment != "" {
		t.Errorf("nullable columns not null: %+v", got)
	}
}

func TestCreateRunStampsCreatedAt(t *testing.T) {
	t.Parallel()

	s := open(t)
	r := newRun(t, "x")
	mustCreate(t, s, r)

	if got := mustGet(t, s, r.ID); time.Since(got.CreatedAt) > time.Minute {
		t.Errorf("created_at = %v", got.CreatedAt)
	}
}

func TestGetRunMissing(t *testing.T) {
	t.Parallel()

	s := open(t)

	if _, err := s.GetRun(t.Context(), "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetRun(nope) = %v, want ErrNotFound", err)
	}
}

func TestFindRunByPrefix(t *testing.T) {
	t.Parallel()

	s := open(t)
	r := newRun(t, "x")
	mustCreate(t, s, r)

	got, err := s.FindRun(t.Context(), r.ID[:8])
	if err != nil {
		t.Fatalf("FindRun: %v", err)
	}

	if got.ID != r.ID {
		t.Errorf("FindRun = %s, want %s", got.ID, r.ID)
	}

	for _, bad := range []string{"ffffffff", "%", ""} {
		if _, err := s.FindRun(t.Context(), bad); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("FindRun(%q) = %v, want ErrNotFound", bad, err)
		}
	}
}

func seedRuns(t *testing.T, s *store.Store) []string {
	t.Helper()

	ids := make([]string, 0, 3)

	for i := range 3 {
		r := newRun(t, "run")
		r.CreatedAt = time.Date(2026, 11, 20, 12, i, 0, 0, time.UTC)

		if i == 1 {
			r.Repo = "slowmonster"
		}

		mustCreate(t, s, r)
		ids = append(ids, r.ID)
	}

	return ids
}

func TestListRunsOrderAndLimit(t *testing.T) {
	t.Parallel()

	s := open(t)
	ids := seedRuns(t, s)

	all := mustList(t, s, store.RunFilter{})
	if len(all) != 3 || all[0].ID != ids[2] || all[2].ID != ids[0] {
		t.Errorf("ListRuns order = %v", runIDs(all))
	}

	if limited := mustList(t, s, store.RunFilter{Limit: 1}); len(limited) != 1 {
		t.Errorf("ListRuns(limit 1) = %d rows", len(limited))
	}
}

func TestListRunsFilters(t *testing.T) {
	t.Parallel()

	s := open(t)
	ids := seedRuns(t, s)

	byRepo := mustList(t, s, store.RunFilter{Repo: "slowmonster"})
	if len(byRepo) != 1 || byRepo[0].ID != ids[1] {
		t.Errorf("ListRuns(repo) = %v", runIDs(byRepo))
	}

	mustUpdateStatus(t, s, ids[0], store.RunRunning, "")

	if queued := mustList(t, s, store.RunFilter{Status: store.RunQueued}); len(queued) != 2 {
		t.Errorf("ListRuns(queued) = %d rows, want 2", len(queued))
	}

	if byWorkflow := mustList(t, s, store.RunFilter{Workflow: "other"}); len(byWorkflow) != 0 {
		t.Errorf("ListRuns(workflow other) = %d rows, want 0", len(byWorkflow))
	}
}

func TestUpdateRunStatusStampsTimes(t *testing.T) {
	t.Parallel()

	s := open(t)
	r := newRun(t, "x")
	mustCreate(t, s, r)

	mustUpdateStatus(t, s, r.ID, store.RunRunning, "")

	got := mustGet(t, s, r.ID)
	if got.StartedAt == nil || got.FinishedAt != nil {
		t.Fatalf("after running: started=%v finished=%v", got.StartedAt, got.FinishedAt)
	}

	started := *got.StartedAt

	for _, st := range []store.RunStatus{store.RunWaiting, store.RunRunning, store.RunFailed} {
		mustUpdateStatus(t, s, r.ID, st, "boom")
	}

	got = mustGet(t, s, r.ID)
	if got.Status != store.RunFailed || got.Error != "boom" || got.FinishedAt == nil {
		t.Errorf("after failed: %+v", got)
	}

	if !got.StartedAt.Equal(started) {
		t.Errorf("started_at changed on second running transition: %v != %v", got.StartedAt, started)
	}
}

func TestUpdateRunStatusMissing(t *testing.T) {
	t.Parallel()

	s := open(t)

	err := s.UpdateRunStatus(t.Context(), "missing", store.RunFailed, "")
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UpdateRunStatus(missing) = %v, want ErrNotFound", err)
	}
}

func TestAddRunCostAndWorktree(t *testing.T) {
	t.Parallel()

	s := open(t)
	r := newRun(t, "x")
	mustCreate(t, s, r)

	for _, delta := range []float64{1.25, 0.5} {
		if err := s.AddRunCost(t.Context(), r.ID, delta); err != nil {
			t.Fatalf("AddRunCost: %v", err)
		}
	}

	if err := s.SetRunWorktree(t.Context(), r.ID, "/home/user/repos/example/trees/factory-x"); err != nil {
		t.Fatalf("SetRunWorktree: %v", err)
	}

	got := mustGet(t, s, r.ID)
	if got.CostUSD != 1.75 {
		t.Errorf("cost = %v, want 1.75", got.CostUSD)
	}

	if got.Worktree != "/home/user/repos/example/trees/factory-x" {
		t.Errorf("worktree = %q", got.Worktree)
	}
}

// seedFinishedRun records a finished run of workflow wf with one 4-turn
// step costing $1.
func seedFinishedRun(t *testing.T, s *store.Store, wf string, status store.RunStatus) {
	t.Helper()

	r := newRun(t, "x")
	r.Workflow = wf
	mustCreate(t, s, r)
	mustUpdateStatus(t, s, r.ID, status, "")

	if err := s.AddRunCost(t.Context(), r.ID, 1); err != nil {
		t.Fatal(err)
	}

	st := newStep(r.ID, 0, "a", store.StepAgent)
	st.NumTurns = 4
	mustCreateStep(t, s, st)
}

func TestStatsByWorkflow(t *testing.T) {
	t.Parallel()

	s := open(t)
	seedFinishedRun(t, s, "implement-spec", store.RunSucceeded)
	seedFinishedRun(t, s, "implement-spec", store.RunFailed)
	seedFinishedRun(t, s, "review", store.RunSucceeded)
	seedFinishedRun(t, s, "review", store.RunRunning) // not finished: excluded

	stats, err := s.StatsByWorkflow(t.Context())
	if err != nil {
		t.Fatalf("StatsByWorkflow: %v", err)
	}

	want := []store.WorkflowStats{
		{Workflow: "implement-spec", Runs: 2, Succeeded: 1, Failed: 1, TotalCostUSD: 2, AvgCostUSD: 1, AvgTurns: 4},
		{Workflow: "review", Runs: 1, Succeeded: 1, TotalCostUSD: 1, AvgCostUSD: 1, AvgTurns: 4},
	}

	if !reflect.DeepEqual(stats, want) {
		t.Errorf("stats =\n%+v\nwant\n%+v", stats, want)
	}
}

func TestParseRunStatus(t *testing.T) {
	t.Parallel()

	if st, err := store.ParseRunStatus(t.Context(), "waiting"); err != nil || st != store.RunWaiting {
		t.Errorf("ParseRunStatus(waiting) = %q, %v", st, err)
	}

	if _, err := store.ParseRunStatus(t.Context(), "done"); !errors.Is(err, store.ErrBadStatus) {
		t.Errorf("ParseRunStatus(done) = %v, want ErrBadStatus", err)
	}

	if !store.RunSucceeded.Terminal() || store.RunWaiting.Terminal() {
		t.Error("Terminal() wrong")
	}
}

func runIDs(runs []store.Run) []string {
	ids := make([]string, 0, len(runs))
	for i := range runs {
		ids = append(ids, runs[i].ID[:8])
	}

	return ids
}
