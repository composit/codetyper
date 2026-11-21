package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/task"
)

// RunStatus is a run's position in its state machine:
// queued → running → waiting → running → succeeded | failed | canceled.
type RunStatus string

// Run statuses.
const (
	RunQueued    RunStatus = "queued"
	RunRunning   RunStatus = "running"
	RunWaiting   RunStatus = "waiting"
	RunSucceeded RunStatus = "succeeded"
	RunFailed    RunStatus = "failed"
	RunCanceled  RunStatus = "canceled"
)

// ErrBadStatus is returned when a status string is not a RunStatus.
var ErrBadStatus = errors.New("store: unknown run status")

var idPrefixPattern = regexp.MustCompile(`^[0-9a-fA-F-]+$`)

// ParseRunStatus validates a status string from a flag or query parameter.
func ParseRunStatus(_ context.Context, s string) (RunStatus, error) {
	switch st := RunStatus(s); st {
	case RunQueued, RunRunning, RunWaiting, RunSucceeded, RunFailed, RunCanceled:
		return st, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrBadStatus, s)
	}
}

// Terminal reports whether no further transitions are possible.
func (s RunStatus) Terminal() bool {
	switch s {
	case RunSucceeded, RunFailed, RunCanceled:
		return true
	case RunQueued, RunRunning, RunWaiting:
		return false
	default:
		return false
	}
}

// Run is one task executed under one workflow in one worktree.
type Run struct {
	CreatedAt    time.Time  `json:"created_at"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	ID           string     `json:"id"`
	Status       RunStatus  `json:"status"`
	Workflow     string     `json:"workflow"`
	WorkflowYAML string     `json:"workflow_yaml,omitempty"`
	Repo         string     `json:"repo"`
	Base         string     `json:"base"`
	Branch       string     `json:"branch"`
	Worktree     string     `json:"worktree,omitempty"`
	Error        string     `json:"error,omitempty"`
	Experiment   string     `json:"experiment,omitempty"`
	Task         task.Task  `json:"task"`
	BudgetUSD    float64    `json:"budget_usd"`
	CostUSD      float64    `json:"cost_usd"`
}

// RunFilter narrows ListRuns. Zero values mean "no filter".
type RunFilter struct {
	Status   RunStatus
	Workflow string
	Repo     string
	Limit    int
}

const runColumns = `id, created_at, started_at, finished_at, status, workflow, workflow_yaml,
	task_json, repo, base, branch, worktree, budget_usd, cost_usd, error, experiment`

// CreateRun inserts r. The caller sets ID (see NewID) and CreatedAt; an empty
// Status becomes queued.
func (s *Store) CreateRun(ctx context.Context, r *Run) error {
	if r.Status == "" {
		r.Status = RunQueued
	}

	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}

	taskJSON, err := json.Marshal(r.Task)
	if err != nil {
		return fmt.Errorf("encoding task: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO runs (`+runColumns+`)
		VALUES (:id, :created_at, :started_at, :finished_at, :status, :workflow, :workflow_yaml,
			:task_json, :repo, :base, :branch, :worktree, :budget_usd, :cost_usd, :error, :experiment)`,
		sql.Named("id", r.ID),
		sql.Named("created_at", formatTime(r.CreatedAt)),
		sql.Named("started_at", nullTime(r.StartedAt)),
		sql.Named("finished_at", nullTime(r.FinishedAt)),
		sql.Named("status", string(r.Status)),
		sql.Named("workflow", r.Workflow),
		sql.Named("workflow_yaml", r.WorkflowYAML),
		sql.Named("task_json", string(taskJSON)),
		sql.Named("repo", r.Repo),
		sql.Named("base", r.Base),
		sql.Named("branch", r.Branch),
		sql.Named("worktree", r.Worktree),
		sql.Named("budget_usd", r.BudgetUSD),
		sql.Named("cost_usd", r.CostUSD),
		sql.Named("error", r.Error),
		sql.Named("experiment", nullString(r.Experiment)),
	)
	if err != nil {
		return fmt.Errorf("inserting run: %w", err)
	}

	return nil
}

// GetRun returns the run with exactly this id.
func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id = :id`, sql.Named("id", id))

	r, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}

	return r, err
}

// FindRun resolves a full id or a unique id prefix, as typed on the CLI.
func (s *Store) FindRun(ctx context.Context, idOrPrefix string) (*Run, error) {
	if idOrPrefix == "" || !idPrefixPattern.MatchString(idOrPrefix) {
		return nil, fmt.Errorf("%w: run %q", ErrNotFound, idOrPrefix)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id LIKE :prefix LIMIT 2`,
		sql.Named("prefix", idOrPrefix+"%"))
	if err != nil {
		return nil, fmt.Errorf("finding run: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; Err() is checked below

	runs, err := collectRuns(rows)
	if err != nil {
		return nil, err
	}

	switch len(runs) {
	case 0:
		return nil, fmt.Errorf("%w: run %q", ErrNotFound, idOrPrefix)
	case 1:
		return &runs[0], nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrAmbiguous, idOrPrefix)
	}
}

// ListRuns returns runs newest first, narrowed by f.
func (s *Store) ListRuns(ctx context.Context, f RunFilter) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+runColumns+` FROM runs
		WHERE (:status = '' OR status = :status)
		  AND (:workflow = '' OR workflow = :workflow)
		  AND (:repo = '' OR repo = :repo)
		ORDER BY created_at DESC, id DESC
		LIMIT :limit`,
		sql.Named("status", string(f.Status)),
		sql.Named("workflow", f.Workflow),
		sql.Named("repo", f.Repo),
		sql.Named("limit", limitOrAll(f.Limit)),
	)
	if err != nil {
		return nil, fmt.Errorf("listing runs: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; Err() is checked below

	return collectRuns(rows)
}

// WorkflowStats is the first metrics readout: how each workflow has been
// doing, over the runs that reached a terminal state.
type WorkflowStats struct {
	Workflow     string  `json:"workflow"`
	Runs         int     `json:"runs"`
	Succeeded    int     `json:"succeeded"`
	Failed       int     `json:"failed"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	AvgCostUSD   float64 `json:"avg_cost_usd"`
	AvgTurns     float64 `json:"avg_turns"`
}

// StatsByWorkflow aggregates finished runs per workflow, costliest first.
func (s *Store) StatsByWorkflow(ctx context.Context) ([]WorkflowStats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.workflow,
		       COUNT(*),
		       SUM(CASE WHEN r.status = 'succeeded' THEN 1 ELSE 0 END),
		       SUM(CASE WHEN r.status = 'failed' THEN 1 ELSE 0 END),
		       COALESCE(SUM(r.cost_usd), 0),
		       COALESCE(AVG(r.cost_usd), 0),
		       COALESCE(AVG((SELECT SUM(st.num_turns) FROM steps st WHERE st.run_id = r.id)), 0)
		FROM runs r
		WHERE r.status IN ('succeeded', 'failed', 'canceled')
		GROUP BY r.workflow
		ORDER BY SUM(r.cost_usd) DESC, r.workflow`)
	if err != nil {
		return nil, fmt.Errorf("aggregating runs: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; Err() is checked below

	var stats []WorkflowStats

	for rows.Next() {
		var ws WorkflowStats
		if err := rows.Scan(&ws.Workflow, &ws.Runs, &ws.Succeeded, &ws.Failed, &ws.TotalCostUSD, &ws.AvgCostUSD, &ws.AvgTurns); err != nil {
			return nil, fmt.Errorf("scanning stats: %w", err)
		}

		stats = append(stats, ws)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating stats: %w", err)
	}

	return stats, nil
}

// UpdateRunStatus moves a run to status, stamping started_at on the first
// transition to running and finished_at on a terminal status. A non-empty
// errMsg is recorded on the run.
func (s *Store) UpdateRunStatus(ctx context.Context, id string, status RunStatus, errMsg string) error {
	now := formatTime(time.Now())

	res, err := s.db.ExecContext(ctx, `
		UPDATE runs SET
			status = :status,
			started_at = CASE WHEN :status = 'running' AND started_at IS NULL THEN :now ELSE started_at END,
			finished_at = CASE WHEN :terminal THEN :now ELSE finished_at END,
			error = CASE WHEN :error <> '' THEN :error ELSE error END
		WHERE id = :id`,
		sql.Named("status", string(status)),
		sql.Named("now", now),
		sql.Named("terminal", status.Terminal()),
		sql.Named("error", errMsg),
		sql.Named("id", id),
	)
	if err != nil {
		return fmt.Errorf("updating run status: %w", err)
	}

	return oneRowAffected(res, id)
}

// SetRunWorktree records where the run's worktree was created.
func (s *Store) SetRunWorktree(ctx context.Context, id, worktree string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET worktree = :worktree WHERE id = :id`,
		sql.Named("worktree", worktree), sql.Named("id", id))
	if err != nil {
		return fmt.Errorf("updating run worktree: %w", err)
	}

	return oneRowAffected(res, id)
}

// AddRunCost adds delta to the run's accumulated cost.
func (s *Store) AddRunCost(ctx context.Context, id string, delta float64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET cost_usd = cost_usd + :delta WHERE id = :id`,
		sql.Named("delta", delta), sql.Named("id", id))
	if err != nil {
		return fmt.Errorf("updating run cost: %w", err)
	}

	return oneRowAffected(res, id)
}

func oneRowAffected(res sql.Result, id string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking affected rows: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}

	return nil
}

func limitOrAll(limit int) int {
	if limit <= 0 {
		return -1 // SQLite: no limit
	}

	return limit
}

type scanner interface {
	Scan(dest ...any) error
}

func scanRun(sc scanner) (*Run, error) {
	var (
		r                                 Run
		createdAt, status, taskJSON       string
		startedAt, finishedAt, experiment sql.NullString
	)

	err := sc.Scan(&r.ID, &createdAt, &startedAt, &finishedAt, &status, &r.Workflow, &r.WorkflowYAML,
		&taskJSON, &r.Repo, &r.Base, &r.Branch, &r.Worktree, &r.BudgetUSD, &r.CostUSD, &r.Error, &experiment)
	if err != nil {
		return nil, fmt.Errorf("scanning run: %w", err)
	}

	if r.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}

	if r.StartedAt, err = timePtr(startedAt); err != nil {
		return nil, err
	}

	if r.FinishedAt, err = timePtr(finishedAt); err != nil {
		return nil, err
	}

	r.Status = RunStatus(status)
	r.Experiment = experiment.String

	if err := json.Unmarshal([]byte(taskJSON), &r.Task); err != nil {
		return nil, fmt.Errorf("decoding task of run %s: %w", r.ID, err)
	}

	return &r, nil
}

func collectRuns(rows *sql.Rows) ([]Run, error) {
	var runs []Run

	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}

		runs = append(runs, *r)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating runs: %w", err)
	}

	return runs, nil
}
