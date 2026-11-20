package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// QuestionKind distinguishes an agent's question from a permission prompt.
type QuestionKind string

// Question kinds.
const (
	QuestionAsk        QuestionKind = "ask"
	QuestionPermission QuestionKind = "permission"
)

// ErrAlreadyAnswered is returned when a question is answered twice.
var ErrAlreadyAnswered = errors.New("store: question already answered")

var questionPrefixPattern = regexp.MustCompile(`^[0-9a-fA-F-]+$`)

// Question is something the factory needs the operator for. Its lifecycle:
// created (the relay or an ask step), notified, then either answered within
// the wait window, or deferred (the agent was told to stop) and answered
// later, at which point the answer is delivered to a resumed step. A
// question past TimeoutAt fails its run.
type Question struct {
	CreatedAt   time.Time       `json:"created_at"`
	TimeoutAt   time.Time       `json:"timeout_at"`
	NotifiedAt  *time.Time      `json:"notified_at,omitempty"`
	AnsweredAt  *time.Time      `json:"answered_at,omitempty"`
	DeferredAt  *time.Time      `json:"deferred_at,omitempty"`
	DeliveredAt *time.Time      `json:"delivered_at,omitempty"`
	ID          string          `json:"id"`
	RunID       string          `json:"run_id"`
	StepID      string          `json:"step_id,omitempty"`
	Kind        QuestionKind    `json:"kind"`
	Prompt      json.RawMessage `json:"prompt"`
	Answer      json.RawMessage `json:"answer,omitempty"`
}

// Answered reports whether the operator has answered.
func (q *Question) Answered() bool { return q.AnsweredAt != nil }

// Deferred reports whether the agent was told to stop and wait.
func (q *Question) Deferred() bool { return q.DeferredAt != nil }

const questionColumns = `id, run_id, step_id, kind, created_at, notified_at, answered_at, deferred_at, delivered_at,
	timeout_at, prompt_json, answer_json`

// CreateQuestion inserts q. The caller sets ID, Kind, Prompt and TimeoutAt;
// CreatedAt defaults to now.
func (s *Store) CreateQuestion(ctx context.Context, q *Question) error {
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO questions (`+questionColumns+`)
		VALUES (:id, :run_id, :step_id, :kind, :created_at, :notified_at, :answered_at, :deferred_at, :delivered_at,
			:timeout_at, :prompt_json, :answer_json)`,
		questionArgs(q)...)
	if err != nil {
		return fmt.Errorf("inserting question: %w", err)
	}

	return nil
}

// GetQuestion returns the question with exactly this id.
func (s *Store) GetQuestion(ctx context.Context, id string) (*Question, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM questions WHERE id = :id`, sql.Named("id", id))

	q, err := scanQuestion(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: question %s", ErrNotFound, id)
	}

	return q, err
}

// FindQuestion resolves a full id or a unique prefix.
func (s *Store) FindQuestion(ctx context.Context, idOrPrefix string) (*Question, error) {
	if idOrPrefix == "" || !questionPrefixPattern.MatchString(idOrPrefix) {
		return nil, fmt.Errorf("%w: question %q", ErrNotFound, idOrPrefix)
	}

	qs, err := s.queryQuestions(ctx, `SELECT `+questionColumns+` FROM questions WHERE id LIKE :prefix LIMIT 2`,
		sql.Named("prefix", idOrPrefix+"%"))
	if err != nil {
		return nil, err
	}

	switch len(qs) {
	case 0:
		return nil, fmt.Errorf("%w: question %q", ErrNotFound, idOrPrefix)
	case 1:
		return &qs[0], nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrAmbiguous, idOrPrefix)
	}
}

// OpenQuestions returns every unanswered question, oldest first; with a
// runID only that run's.
func (s *Store) OpenQuestions(ctx context.Context, runID string) ([]Question, error) {
	return s.queryQuestions(ctx, `
		SELECT `+questionColumns+` FROM questions
		WHERE answered_at IS NULL AND (:run_id = '' OR run_id = :run_id)
		ORDER BY created_at`,
		sql.Named("run_id", runID))
}

// PendingDeliveries returns a step's deferred questions whose answers have
// not reached a resumed step yet, answered or not.
func (s *Store) PendingDeliveries(ctx context.Context, stepID string) ([]Question, error) {
	return s.queryQuestions(ctx, `
		SELECT `+questionColumns+` FROM questions
		WHERE step_id = :step_id AND deferred_at IS NOT NULL AND delivered_at IS NULL
		ORDER BY created_at`,
		sql.Named("step_id", stepID))
}

// ExpiredQuestions returns unanswered questions whose timeout has passed.
func (s *Store) ExpiredQuestions(ctx context.Context, now time.Time) ([]Question, error) {
	return s.queryQuestions(ctx, `
		SELECT `+questionColumns+` FROM questions
		WHERE answered_at IS NULL AND timeout_at <= :now
		ORDER BY created_at`,
		sql.Named("now", formatTime(now)))
}

// AnswerQuestion records the operator's answer; answering twice is an error.
func (s *Store) AnswerQuestion(ctx context.Context, id string, answer json.RawMessage) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE questions SET answered_at = :now, answer_json = :answer
		WHERE id = :id AND answered_at IS NULL`,
		sql.Named("now", formatTime(time.Now())),
		sql.Named("answer", string(answer)),
		sql.Named("id", id))
	if err != nil {
		return fmt.Errorf("answering question: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking affected rows: %w", err)
	}

	if n == 0 {
		if _, errGet := s.GetQuestion(ctx, id); errGet != nil {
			return errGet
		}

		return fmt.Errorf("%w: %s", ErrAlreadyAnswered, id)
	}

	return nil
}

// StampQuestion sets one of the lifecycle timestamps (notified_at,
// deferred_at, delivered_at) to now.
func (s *Store) StampQuestion(ctx context.Context, id, column string) error {
	switch column {
	case "notified_at", "deferred_at", "delivered_at":
	default:
		return fmt.Errorf("%w: cannot stamp %q", ErrNotFound, column)
	}

	res, err := s.db.ExecContext(ctx, `UPDATE questions SET `+column+` = :now WHERE id = :id`, //nolint:gosec // column is one of three literals checked above
		sql.Named("now", formatTime(time.Now())), sql.Named("id", id))
	if err != nil {
		return fmt.Errorf("stamping question %s: %w", column, err)
	}

	return oneRowAffected(res, id)
}

func questionArgs(q *Question) []any {
	return []any{
		sql.Named("id", q.ID),
		sql.Named("run_id", q.RunID),
		sql.Named("step_id", nullString(q.StepID)),
		sql.Named("kind", string(q.Kind)),
		sql.Named("created_at", formatTime(q.CreatedAt)),
		sql.Named("notified_at", nullTime(q.NotifiedAt)),
		sql.Named("answered_at", nullTime(q.AnsweredAt)),
		sql.Named("deferred_at", nullTime(q.DeferredAt)),
		sql.Named("delivered_at", nullTime(q.DeliveredAt)),
		sql.Named("timeout_at", formatTime(q.TimeoutAt)),
		sql.Named("prompt_json", rawOrEmptyObject(q.Prompt)),
		sql.Named("answer_json", nullRaw(q.Answer)),
	}
}

func (s *Store) queryQuestions(ctx context.Context, query string, args ...any) ([]Question, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying questions: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; Err() is checked below

	var qs []Question

	for rows.Next() {
		q, err := scanQuestion(rows)
		if err != nil {
			return nil, err
		}

		qs = append(qs, *q)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating questions: %w", err)
	}

	return qs, nil
}

func scanQuestion(sc scanner) (*Question, error) {
	var (
		q                                             Question
		kind, createdAt, timeoutAt, prompt            string
		stepID, notified, answered, deferred, deliver sql.NullString
		answer                                        sql.NullString
	)

	err := sc.Scan(&q.ID, &q.RunID, &stepID, &kind, &createdAt, &notified, &answered, &deferred, &deliver,
		&timeoutAt, &prompt, &answer)
	if err != nil {
		return nil, fmt.Errorf("scanning question: %w", err)
	}

	if q.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}

	if q.TimeoutAt, err = parseTime(timeoutAt); err != nil {
		return nil, err
	}

	for dst, src := range map[**time.Time]sql.NullString{&q.NotifiedAt: notified, &q.AnsweredAt: answered, &q.DeferredAt: deferred, &q.DeliveredAt: deliver} {
		if *dst, err = timePtr(src); err != nil {
			return nil, err
		}
	}

	q.StepID = stepID.String
	q.Kind = QuestionKind(kind)
	q.Prompt = json.RawMessage(prompt)

	if answer.Valid {
		q.Answer = json.RawMessage(answer.String)
	}

	return &q, nil
}
