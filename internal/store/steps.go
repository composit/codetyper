package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// StepKind is what a workflow step does.
type StepKind string

// Step kinds.
const (
	StepAgent   StepKind = "agent"
	StepCommand StepKind = "command"
	StepAsk     StepKind = "ask"
)

// StepStatus is a step attempt's state.
type StepStatus string

// Step statuses.
const (
	StepRunning   StepStatus = "running"
	StepWaiting   StepStatus = "waiting"
	StepSucceeded StepStatus = "succeeded"
	StepFailed    StepStatus = "failed"
)

// Step is one attempt at one workflow step of a run. The resolved levers and
// prompt are copied onto it (InputJSON) so analysis never has to re-derive
// precedence, and every cost field comes straight from the agent's result.
type Step struct {
	StartedAt        time.Time       `json:"started_at"`
	FinishedAt       *time.Time      `json:"finished_at,omitempty"`
	ID               string          `json:"id"`
	RunID            string          `json:"run_id"`
	Name             string          `json:"name"`
	Kind             StepKind        `json:"kind"`
	Status           StepStatus      `json:"status"`
	SessionID        string          `json:"session_id,omitempty"`
	Subtype          string          `json:"subtype,omitempty"`
	Error            string          `json:"error,omitempty"`
	InputJSON        json.RawMessage `json:"input,omitempty"`
	OutputJSON       json.RawMessage `json:"output,omitempty"`
	CostUSD          float64         `json:"cost_usd"`
	InputTokens      int64           `json:"input_tokens"`
	OutputTokens     int64           `json:"output_tokens"`
	CacheReadTokens  int64           `json:"cache_read_tokens"`
	CacheWriteTokens int64           `json:"cache_write_tokens"`
	DurationMS       int64           `json:"duration_ms"`
	Idx              int             `json:"idx"`
	Attempt          int             `json:"attempt"`
	NumTurns         int             `json:"num_turns"`
}

const stepColumns = `id, run_id, idx, name, kind, attempt, status, started_at, finished_at, input_json,
	output_json, session_id, cost_usd, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
	num_turns, duration_ms, subtype, error`

// CreateStep inserts a step attempt in status running. The caller sets ID;
// Attempt defaults to 1 and StartedAt to now.
func (s *Store) CreateStep(ctx context.Context, st *Step) error {
	if st.Attempt == 0 {
		st.Attempt = 1
	}

	if st.Status == "" {
		st.Status = StepRunning
	}

	if st.StartedAt.IsZero() {
		st.StartedAt = time.Now()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO steps (`+stepColumns+`)
		VALUES (:id, :run_id, :idx, :name, :kind, :attempt, :status, :started_at, :finished_at, :input_json,
			:output_json, :session_id, :cost_usd, :input_tokens, :output_tokens, :cache_read_tokens, :cache_write_tokens,
			:num_turns, :duration_ms, :subtype, :error)`,
		stepArgs(st)...)
	if err != nil {
		return fmt.Errorf("inserting step: %w", err)
	}

	return nil
}

// UpdateStep writes back every mutable column of st (status, finished_at,
// output, session, metrics, error) after an attempt ends or parks.
func (s *Store) UpdateStep(ctx context.Context, st *Step) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE steps SET
			status = :status, finished_at = :finished_at, input_json = :input_json, output_json = :output_json,
			session_id = :session_id, cost_usd = :cost_usd, input_tokens = :input_tokens,
			output_tokens = :output_tokens, cache_read_tokens = :cache_read_tokens,
			cache_write_tokens = :cache_write_tokens, num_turns = :num_turns, duration_ms = :duration_ms,
			subtype = :subtype, error = :error
		WHERE id = :id`,
		stepArgs(st)...)
	if err != nil {
		return fmt.Errorf("updating step: %w", err)
	}

	return oneRowAffected(res, st.ID)
}

// GetStep returns one step attempt.
func (s *Store) GetStep(ctx context.Context, id string) (*Step, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+stepColumns+` FROM steps WHERE id = :id`, sql.Named("id", id))

	st, err := scanStep(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: step %s", ErrNotFound, id)
	}

	return st, err
}

// ListSteps returns a run's step attempts in the order they started, which
// is not step order once an on_fail resume has re-run an earlier step.
func (s *Store) ListSteps(ctx context.Context, runID string) ([]Step, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+stepColumns+` FROM steps WHERE run_id = :run_id ORDER BY started_at, id`,
		sql.Named("run_id", runID))
	if err != nil {
		return nil, fmt.Errorf("listing steps: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; Err() is checked below

	var steps []Step

	for rows.Next() {
		st, err := scanStep(rows)
		if err != nil {
			return nil, err
		}

		steps = append(steps, *st)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating steps: %w", err)
	}

	return steps, nil
}

// LastStep returns the most recently started step attempt of a run, or
// ErrNotFound when the run has not started a step yet. Start order, not step
// order: an on_fail resume of an earlier step can be the latest attempt.
func (s *Store) LastStep(ctx context.Context, runID string) (*Step, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+stepColumns+` FROM steps WHERE run_id = :run_id ORDER BY started_at DESC, id DESC LIMIT 1`,
		sql.Named("run_id", runID))

	st, err := scanStep(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: no steps for run %s", ErrNotFound, runID)
	}

	return st, err
}

// SetRunWorkflowYAML snapshots the workflow definition a run executes under.
func (s *Store) SetRunWorkflowYAML(ctx context.Context, id, yaml string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET workflow_yaml = :yaml WHERE id = :id`,
		sql.Named("yaml", yaml), sql.Named("id", id))
	if err != nil {
		return fmt.Errorf("updating run workflow: %w", err)
	}

	return oneRowAffected(res, id)
}

// SessionCost sums the cost already recorded for a Claude session across
// earlier attempts, excluding the attempt exceptID. A resumed session
// reports its running total, so an attempt's own cost is the difference.
func (s *Store) SessionCost(ctx context.Context, sessionID, exceptID string) (float64, error) {
	var cost float64

	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0) FROM steps
		WHERE session_id = :session_id AND id <> :except`,
		sql.Named("session_id", sessionID), sql.Named("except", exceptID)).Scan(&cost)
	if err != nil {
		return 0, fmt.Errorf("summing session cost: %w", err)
	}

	return cost, nil
}

// RunCost sums the recorded cost of a run's step attempts.
func (s *Store) RunCost(ctx context.Context, runID string) (float64, error) {
	var cost float64

	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_usd), 0) FROM steps WHERE run_id = :run_id`,
		sql.Named("run_id", runID)).Scan(&cost)
	if err != nil {
		return 0, fmt.Errorf("summing run cost: %w", err)
	}

	return cost, nil
}

// CostSince sums the cost of every step attempt started at or after t, which
// is what the daily cap is checked against.
func (s *Store) CostSince(ctx context.Context, t time.Time) (float64, error) {
	var cost float64

	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_usd), 0) FROM steps WHERE started_at >= :since`,
		sql.Named("since", formatTime(t))).Scan(&cost)
	if err != nil {
		return 0, fmt.Errorf("summing cost since %s: %w", t, err)
	}

	return cost, nil
}

func stepArgs(st *Step) []any {
	return []any{
		sql.Named("id", st.ID),
		sql.Named("run_id", st.RunID),
		sql.Named("idx", st.Idx),
		sql.Named("name", st.Name),
		sql.Named("kind", string(st.Kind)),
		sql.Named("attempt", st.Attempt),
		sql.Named("status", string(st.Status)),
		sql.Named("started_at", formatTime(st.StartedAt)),
		sql.Named("finished_at", nullTime(st.FinishedAt)),
		sql.Named("input_json", rawOrEmptyObject(st.InputJSON)),
		sql.Named("output_json", nullRaw(st.OutputJSON)),
		sql.Named("session_id", nullString(st.SessionID)),
		sql.Named("cost_usd", st.CostUSD),
		sql.Named("input_tokens", st.InputTokens),
		sql.Named("output_tokens", st.OutputTokens),
		sql.Named("cache_read_tokens", st.CacheReadTokens),
		sql.Named("cache_write_tokens", st.CacheWriteTokens),
		sql.Named("num_turns", st.NumTurns),
		sql.Named("duration_ms", st.DurationMS),
		sql.Named("subtype", st.Subtype),
		sql.Named("error", st.Error),
	}
}

func scanStep(sc scanner) (*Step, error) {
	var (
		st                             Step
		kind, status, startedAt, input string
		finishedAt, output, sessionID  sql.NullString
	)

	err := sc.Scan(&st.ID, &st.RunID, &st.Idx, &st.Name, &kind, &st.Attempt, &status, &startedAt, &finishedAt, &input,
		&output, &sessionID, &st.CostUSD, &st.InputTokens, &st.OutputTokens, &st.CacheReadTokens, &st.CacheWriteTokens,
		&st.NumTurns, &st.DurationMS, &st.Subtype, &st.Error)
	if err != nil {
		return nil, fmt.Errorf("scanning step: %w", err)
	}

	if st.StartedAt, err = parseTime(startedAt); err != nil {
		return nil, err
	}

	if st.FinishedAt, err = timePtr(finishedAt); err != nil {
		return nil, err
	}

	st.Kind = StepKind(kind)
	st.Status = StepStatus(status)
	st.SessionID = sessionID.String
	st.InputJSON = json.RawMessage(input)

	if output.Valid {
		st.OutputJSON = json.RawMessage(output.String)
	}

	return &st, nil
}

func rawOrEmptyObject(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}

	return string(raw)
}

func nullRaw(raw json.RawMessage) sql.NullString {
	return sql.NullString{String: string(raw), Valid: len(raw) > 0}
}
