package store_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

func newQuestion(runID, stepID string, kind store.QuestionKind) *store.Question {
	return &store.Question{
		ID:        store.NewID(),
		RunID:     runID,
		StepID:    stepID,
		Kind:      kind,
		TimeoutAt: time.Now().Add(time.Hour),
		Prompt:    json.RawMessage(`{"question":"which color?"}`),
	}
}

func mustCreateQuestion(t *testing.T, s *store.Store, q *store.Question) {
	t.Helper()

	if err := s.CreateQuestion(t.Context(), q); err != nil {
		t.Fatalf("CreateQuestion: %v", err)
	}
}

func mustStamp(t *testing.T, s *store.Store, id, column string) {
	t.Helper()

	if err := s.StampQuestion(t.Context(), id, column); err != nil {
		t.Fatalf("StampQuestion(%s): %v", column, err)
	}
}

func openCount(t *testing.T, s *store.Store, runID string) int {
	t.Helper()

	open, err := s.OpenQuestions(t.Context(), runID)
	if err != nil {
		t.Fatalf("OpenQuestions: %v", err)
	}

	return len(open)
}

func pendingCount(t *testing.T, s *store.Store, stepID string) int {
	t.Helper()

	pending, err := s.PendingDeliveries(t.Context(), stepID)
	if err != nil {
		t.Fatalf("PendingDeliveries: %v", err)
	}

	return len(pending)
}

func TestQuestionOpenDeferAnswer(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)
	q := newQuestion(st.RunID, st.ID, store.QuestionAsk)
	mustCreateQuestion(t, s, q)

	if openCount(t, s, "") != 1 || pendingCount(t, s, st.ID) != 0 {
		t.Fatal("new question should be open and not pending delivery")
	}

	mustStamp(t, s, q.ID, "notified_at")
	mustStamp(t, s, q.ID, "deferred_at")

	if pendingCount(t, s, st.ID) != 1 {
		t.Fatal("deferred question should be pending delivery")
	}

	if err := s.AnswerQuestion(t.Context(), q.ID, json.RawMessage(`{"answer":"blue"}`)); err != nil {
		t.Fatalf("AnswerQuestion: %v", err)
	}

	got, err := s.FindQuestion(t.Context(), q.ID[:8])
	if err != nil {
		t.Fatalf("FindQuestion: %v", err)
	}

	if !got.Answered() || string(got.Answer) != `{"answer":"blue"}` || got.NotifiedAt == nil || got.StepID != st.ID {
		t.Errorf("question = %+v", got)
	}
}

func TestQuestionAnswerOnce(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)
	q := newQuestion(st.RunID, st.ID, store.QuestionAsk)
	mustCreateQuestion(t, s, q)

	if err := s.AnswerQuestion(t.Context(), q.ID, json.RawMessage(`{"answer":"blue"}`)); err != nil {
		t.Fatalf("AnswerQuestion: %v", err)
	}

	if err := s.AnswerQuestion(t.Context(), q.ID, json.RawMessage(`{"answer":"red"}`)); !errors.Is(err, store.ErrAlreadyAnswered) {
		t.Errorf("second answer = %v, want ErrAlreadyAnswered", err)
	}
}

func TestQuestionDelivery(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)
	q := newQuestion(st.RunID, st.ID, store.QuestionAsk)
	mustCreateQuestion(t, s, q)
	mustStamp(t, s, q.ID, "deferred_at")

	if err := s.AnswerQuestion(t.Context(), q.ID, json.RawMessage(`{"answer":"blue"}`)); err != nil {
		t.Fatalf("AnswerQuestion: %v", err)
	}

	// Answered but still pending delivery until a resumed step takes it.
	if openCount(t, s, st.RunID) != 0 || pendingCount(t, s, st.ID) != 1 {
		t.Fatal("answered question should be closed but pending delivery")
	}

	mustStamp(t, s, q.ID, "delivered_at")

	if pendingCount(t, s, st.ID) != 0 {
		t.Error("delivered question should no longer be pending")
	}
}

func TestQuestionErrors(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)

	if _, err := s.GetQuestion(t.Context(), "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetQuestion(nope) = %v", err)
	}

	if err := s.AnswerQuestion(t.Context(), "nope", json.RawMessage(`{}`)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AnswerQuestion(nope) = %v", err)
	}

	q := newQuestion(st.RunID, st.ID, store.QuestionPermission)
	if err := s.CreateQuestion(t.Context(), q); err != nil {
		t.Fatal(err)
	}

	if err := s.StampQuestion(t.Context(), q.ID, "answer_json"); err == nil {
		t.Error("StampQuestion must refuse arbitrary columns")
	}
}

func TestExpiredQuestions(t *testing.T) {
	t.Parallel()

	s, st := runWithStep(t)

	stale := newQuestion(st.RunID, st.ID, store.QuestionAsk)
	stale.TimeoutAt = time.Now().Add(-time.Minute)

	fresh := newQuestion(st.RunID, st.ID, store.QuestionAsk)

	for _, q := range []*store.Question{stale, fresh} {
		if err := s.CreateQuestion(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}

	expired, err := s.ExpiredQuestions(t.Context(), time.Now())
	if err != nil || len(expired) != 1 || expired[0].ID != stale.ID {
		t.Errorf("ExpiredQuestions = %+v, %v", expired, err)
	}
}
