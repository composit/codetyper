package inbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
)

type recorder struct {
	sent  []inbox.Notification
	mu    sync.Mutex
	calls int
	fail  bool
}

func (r *recorder) Notify(_ context.Context, n *inbox.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls++
	r.sent = append(r.sent, *n)

	if r.fail {
		return errors.New("ntfy down") //nolint:err113 // test double
	}

	return nil
}

func (r *recorder) last() inbox.Notification {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.sent[len(r.sent)-1]
}

// answerWhenOpen answers the newest question through the store, like the
// CLI would, once the run has count open questions.
func answerWhenOpen(s *store.Store, runID string, count int, answer json.RawMessage) {
	for {
		open, err := s.OpenQuestions(context.Background(), runID)
		if err == nil && len(open) == count {
			_ = s.AnswerQuestion(context.Background(), open[count-1].ID, answer) //nolint:errcheck // asserted via the response

			return
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func setup(t *testing.T, wait time.Duration) (*inbox.Inbox, *store.Store, *recorder, *store.Step) {
	t.Helper()

	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	r := &store.Run{ID: store.NewID(), Workflow: "w", Repo: "p", Base: "main", Branch: "b", Task: task.Task{Workflow: "w", Repo: "p", Title: "Export things"}}
	if err := s.CreateRun(t.Context(), r); err != nil {
		t.Fatal(err)
	}

	st := &store.Step{ID: store.NewID(), RunID: r.ID, Name: "implement", Kind: store.StepAgent}
	if err := s.CreateStep(t.Context(), st); err != nil {
		t.Fatal(err)
	}

	rec := &recorder{}
	ib := &inbox.Inbox{Store: s, Notifier: rec, Wait: wait, Timeout: time.Hour, Poll: 20 * time.Millisecond, InboxURL: "http://factory-host:7777/inbox"}

	return ib, s, rec, st
}

func TestAskAnsweredInTime(t *testing.T) {
	t.Parallel()

	ib, s, rec, st := setup(t, 5*time.Second)

	go answerWhenOpen(s, st.RunID, 1, json.RawMessage(`{"answer":"blue"}`))

	resp, err := ib.Ask(t.Context(), st.RunID, &relay.AskRequest{Question: "which color?", Options: []string{"red", "blue"}})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	if resp.Deferred || resp.Answer != "blue" {
		t.Errorf("response = %+v", resp)
	}

	assertAnsweredInTime(t, s, rec, st)
}

func assertAnsweredInTime(t *testing.T, s *store.Store, rec *recorder, st *store.Step) {
	t.Helper()

	n := rec.last()
	if n.Title != "codetyper: Export things" || n.ClickURL != "http://factory-host:7777/inbox" || n.Body != "needs an answer: which color?" {
		t.Errorf("notification = %+v", n)
	}

	pending, err := s.PendingDeliveries(t.Context(), st.ID)
	if err != nil || len(pending) != 0 {
		t.Errorf("answered-in-time question must not be deferred: %+v, %v", pending, err)
	}
}

func TestAskDeferredAfterWait(t *testing.T) {
	t.Parallel()

	ib, s, rec, st := setup(t, 50*time.Millisecond)

	resp, err := ib.Ask(t.Context(), st.RunID, &relay.AskRequest{Question: "really?"})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	if !resp.Deferred || resp.Answer != "" {
		t.Errorf("response = %+v", resp)
	}

	pending, err := s.PendingDeliveries(t.Context(), st.ID)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}

	q := pending[0]
	if !q.Deferred() || q.Answered() || q.NotifiedAt == nil || rec.calls != 1 {
		t.Errorf("deferred question = %+v calls=%d", q, rec.calls)
	}
}

func TestPermissionAllowedByStepRules(t *testing.T) {
	t.Parallel()

	ib, s, rec, st := setup(t, 50*time.Millisecond)
	st.InputJSON = json.RawMessage(`{"allowed_tools":["mcp__codetyper__ask_user","Bash(go *)","Bash(echo *)"]}`)

	if err := s.UpdateStep(t.Context(), st); err != nil {
		t.Fatal(err)
	}

	d, err := ib.Permission(t.Context(), st.RunID, &relay.PermissionRequest{ToolName: "Bash", Input: json.RawMessage(`{"command":"go test ./... 2>&1; echo done"}`)})
	if err != nil {
		t.Fatalf("Permission: %v", err)
	}

	if d.Behavior != relay.BehaviorAllow || rec.calls != 0 {
		t.Errorf("decision = %+v, notifications = %d; want allow without asking", d, rec.calls)
	}

	if open, errOpen := s.OpenQuestions(t.Context(), st.RunID); errOpen != nil || len(open) != 0 {
		t.Errorf("rule-allowed call must not create a question: %+v, %v", open, errOpen)
	}
}

func TestPermissionTimesOutAsDeny(t *testing.T) {
	t.Parallel()

	ib, s, _, st := setup(t, 50*time.Millisecond)
	req := &relay.PermissionRequest{ToolName: "WebFetch", Input: json.RawMessage(`{"url":"https://x"}`)}

	d, err := ib.Permission(t.Context(), st.RunID, req)
	if err != nil {
		t.Fatalf("Permission: %v", err)
	}

	if d.Behavior != relay.BehaviorDeny || d.Message != inbox.DeniedTimeout {
		t.Errorf("timed-out decision = %+v", d)
	}

	// The timed-out prompt is closed with the automatic denial, not deferred.
	if open, errOpen := s.OpenQuestions(t.Context(), st.RunID); errOpen != nil || len(open) != 0 {
		t.Errorf("timed-out permission still open: %+v, %v", open, errOpen)
	}

	if pending, errPending := s.PendingDeliveries(t.Context(), st.ID); errPending != nil || len(pending) != 0 {
		t.Errorf("timed-out permission pending delivery: %+v, %v", pending, errPending)
	}
}

func TestPermissionDecidedInTime(t *testing.T) {
	t.Parallel()

	ib, s, _, st := setup(t, 5*time.Second)
	req := &relay.PermissionRequest{ToolName: "WebFetch", Input: json.RawMessage(`{"url":"https://x"}`)}

	go answerWhenOpen(s, st.RunID, 1, json.RawMessage(`{"behavior":"allow"}`))

	d, err := ib.Permission(t.Context(), st.RunID, req)
	if err != nil {
		t.Fatalf("Permission: %v", err)
	}

	if d.Behavior != relay.BehaviorAllow || string(d.UpdatedInput) != `{"url":"https://x"}` {
		t.Errorf("allowed decision = %+v", d)
	}
}

func TestAskWithoutRunningStep(t *testing.T) {
	t.Parallel()

	ib, s, _, st := setup(t, time.Second)
	st.Status = store.StepSucceeded

	if err := s.UpdateStep(t.Context(), st); err != nil {
		t.Fatal(err)
	}

	if _, err := ib.Ask(t.Context(), st.RunID, &relay.AskRequest{Question: "?"}); !errors.Is(err, inbox.ErrNoRunningStep) {
		t.Errorf("Ask = %v, want ErrNoRunningStep", err)
	}
}

func TestNotifierFailureDoesNotBlockQuestion(t *testing.T) {
	t.Parallel()

	ib, s, rec, st := setup(t, 50*time.Millisecond)
	rec.fail = true

	if _, err := ib.Ask(t.Context(), st.RunID, &relay.AskRequest{Question: "?"}); err != nil {
		t.Fatalf("Ask: %v", err)
	}

	open, err := s.OpenQuestions(t.Context(), st.RunID)
	if err != nil || len(open) != 1 || open[0].NotifiedAt != nil {
		t.Errorf("question = %+v, %v", open, err)
	}
}
