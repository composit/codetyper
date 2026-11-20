package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Event is one recorded observation about a run: a protocol line from the
// agent, a chunk of command output, or a state change.
type Event struct {
	TS      time.Time `json:"ts"`
	RunID   string    `json:"run_id"`
	StepID  string    `json:"step_id,omitempty"`
	Kind    string    `json:"kind"`
	Payload string    `json:"payload"`
	ID      int64     `json:"id"`
}

// AppendEvent records an event; stepID may be empty for run-level events.
func (s *Store) AppendEvent(ctx context.Context, ev *Event) error {
	if ev.TS.IsZero() {
		ev.TS = time.Now()
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO events (run_id, step_id, ts, kind, payload)
		VALUES (:run_id, :step_id, :ts, :kind, :payload)`,
		sql.Named("run_id", ev.RunID),
		sql.Named("step_id", nullString(ev.StepID)),
		sql.Named("ts", formatTime(ev.TS)),
		sql.Named("kind", ev.Kind),
		sql.Named("payload", ev.Payload),
	)
	if err != nil {
		return fmt.Errorf("inserting event: %w", err)
	}

	if ev.ID, err = res.LastInsertId(); err != nil {
		return fmt.Errorf("reading event id: %w", err)
	}

	return nil
}

// ListEvents returns a run's events with id > afterID, oldest first, at most
// limit rows (0 for all). Pass the last id seen to tail a run.
func (s *Store) ListEvents(ctx context.Context, runID string, afterID int64, limit int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, step_id, ts, kind, payload FROM events
		WHERE run_id = :run_id AND id > :after
		ORDER BY id
		LIMIT :limit`,
		sql.Named("run_id", runID),
		sql.Named("after", afterID),
		sql.Named("limit", limitOrAll(limit)),
	)
	if err != nil {
		return nil, fmt.Errorf("listing events: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; Err() is checked below

	var events []Event

	for rows.Next() {
		var (
			ev     Event
			stepID sql.NullString
			ts     string
		)

		if errScan := rows.Scan(&ev.ID, &ev.RunID, &stepID, &ts, &ev.Kind, &ev.Payload); errScan != nil {
			return nil, fmt.Errorf("scanning event: %w", errScan)
		}

		if ev.TS, err = parseTime(ts); err != nil {
			return nil, err
		}

		ev.StepID = stepID.String
		events = append(events, ev)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating events: %w", err)
	}

	return events, nil
}
