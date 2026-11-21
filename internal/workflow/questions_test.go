package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/fake"
	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

// deferringHook opens a question for the running step and defers it, as the
// relay does when nobody answers within the wait window.
func deferringHook(s *store.Store, runID string) func(context.Context, *agent.Spec) error {
	return func(ctx context.Context, _ *agent.Spec) error {
		st, err := s.LastStep(ctx, runID)
		if err != nil {
			return fmt.Errorf("hook: last step: %w", err)
		}

		q := &store.Question{
			ID: store.NewID(), RunID: runID, StepID: st.ID, Kind: store.QuestionAsk,
			TimeoutAt: time.Now().Add(time.Hour), Prompt: json.RawMessage(`{"question":"Which color?"}`),
		}

		if errCreate := s.CreateQuestion(ctx, q); errCreate != nil {
			return fmt.Errorf("hook: create: %w", errCreate)
		}

		if errStamp := s.StampQuestion(ctx, q.ID, "deferred_at"); errStamp != nil {
			return fmt.Errorf("hook: defer: %w", errStamp)
		}

		return nil
	}
}

// parkedRun runs a workflow whose agent step defers a question, and returns
// the environment with the run parked.
func parkedRun(t *testing.T) (*env, *store.Run) {
	t.Helper()

	e := newEnv(t)
	e.workflow(t, "qa", "name: qa\nsteps:\n  - {name: a, kind: agent, prompt: p}\n  - {name: c, kind: command, run: 'echo done'}\n")
	r := e.newRun(t, "qa", 10)

	first := ok(0.1, `"stopping for the operator"`)
	first.Hook = deferringHook(e.store, r.ID)

	e.agent = fake.New(first, ok(0.3, `{}`)) // running total; the attempt itself is 0.2
	e.runner.Agent = e.agent

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("first Run: %v", err)
	}

	return e, r
}

func mustAnswerOpen(t *testing.T, s *store.Store, runID, answer string) *store.Question {
	t.Helper()

	open, err := s.OpenQuestions(t.Context(), runID)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %+v, %v", open, err)
	}

	if err := s.AnswerQuestion(t.Context(), open[0].ID, json.RawMessage(answer)); err != nil {
		t.Fatal(err)
	}

	return &open[0]
}

func TestRunParksOnDeferredQuestion(t *testing.T) {
	t.Parallel()

	e, r := parkedRun(t)

	if got := e.run(t, r.ID); got.Status != store.RunWaiting || got.CostUSD != 0.1 {
		t.Fatalf("after deferral: %+v", got)
	}

	if steps := e.steps(t, r.ID); strings.Join(steps, ",") != "a#1:waiting" {
		t.Fatalf("steps = %v", steps)
	}

	// Nothing to do while the question is open.
	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("Run while parked: %v", err)
	}

	if e.agent.Calls() != 1 {
		t.Fatalf("agent called while parked: %d", e.agent.Calls())
	}
}

func TestRunResumesWithAnswer(t *testing.T) {
	t.Parallel()

	e, r := parkedRun(t)
	q := mustAnswerOpen(t, e.store, r.ID, `{"answer":"blue"}`)

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("resumed Run: %v", err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunSucceeded || got.CostUSD < 0.29 {
		t.Errorf("after resume: %+v", got)
	}

	if steps := e.steps(t, r.ID); strings.Join(steps, ",") != "a#1:waiting,a#2:succeeded,c#1:succeeded" {
		t.Errorf("steps = %v", steps)
	}

	assertResumedWithAnswer(t, e, q.ID)
}

func assertResumedWithAnswer(t *testing.T, e *env, questionID string) {
	t.Helper()

	specs := e.agent.Specs()
	if len(specs) != 2 || !specs[1].Resume || specs[1].SessionID != specs[0].SessionID {
		t.Fatalf("resume specs = %+v", specs)
	}

	if !strings.Contains(specs[1].Prompt, "Q: Which color?") || !strings.Contains(specs[1].Prompt, "A: blue") {
		t.Errorf("resume prompt = %q", specs[1].Prompt)
	}

	got, err := e.store.GetQuestion(t.Context(), questionID)
	if err != nil || got.DeliveredAt == nil {
		t.Errorf("question not marked delivered: %+v, %v", got, err)
	}
}

func TestAskStepParksAndCompletesWithAnswer(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.runner.Inbox = &inbox.Inbox{Store: e.store, Notifier: inbox.LogNotifier{}, Wait: time.Second, Timeout: time.Hour}
	e.workflow(t, "ask", `
name: ask
steps:
  - name: q
    kind: ask
    prompt: "Ship {{ .task.title }}?"
    options: [yes, no]
  - name: c
    kind: command
    run: "printf '%s' \"$STEP_Q_ANSWER\" > answer.txt"
`)
	r := e.newRun(t, "ask", 10)

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("first Run: %v", err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunWaiting {
		t.Fatalf("after ask: %+v", got)
	}

	q := mustAnswerOpen(t, e.store, r.ID, `{"answer":"yes"}`)
	assertAskQuestion(t, q)

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("resumed Run: %v", err)
	}

	got := e.run(t, r.ID)
	if got.Status != store.RunSucceeded {
		t.Fatalf("after answer: %+v", got)
	}

	if steps := e.steps(t, r.ID); strings.Join(steps, ",") != "q#1:succeeded,c#1:succeeded" {
		t.Errorf("steps = %v", steps)
	}

	answer, err := os.ReadFile(filepath.Join(got.Worktree, "answer.txt"))
	if err != nil || string(answer) != "yes" {
		t.Errorf("answer.txt = %q, %v", answer, err)
	}
}

func assertAskQuestion(t *testing.T, q *store.Question) {
	t.Helper()

	if q.Kind != store.QuestionAsk || !q.Deferred() {
		t.Errorf("question = %+v", q)
	}

	if !strings.Contains(string(q.Prompt), "Ship Export things?") || !strings.Contains(string(q.Prompt), `"options":["yes","no"]`) {
		t.Errorf("prompt = %s", q.Prompt)
	}
}

func TestExpireFailsParkedRuns(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.runner.Inbox = &inbox.Inbox{Store: e.store, Notifier: inbox.LogNotifier{}, Wait: time.Second, Timeout: -time.Minute}
	e.workflow(t, "ask", "name: ask\nsteps:\n  - {name: q, kind: ask, prompt: 'ok?'}\n")
	r := e.newRun(t, "ask", 10)

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}

	failed, err := workflow.Expire(t.Context(), e.store, time.Now())
	if err != nil || len(failed) != 1 || failed[0] != r.ID {
		t.Fatalf("Expire = %v, %v", failed, err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunFailed || !strings.Contains(got.Error, "unanswered") {
		t.Errorf("run = %+v", got)
	}

	if open, err := e.store.OpenQuestions(t.Context(), r.ID); err != nil || len(open) != 0 {
		t.Errorf("expired question still open: %+v, %v", open, err)
	}
}
