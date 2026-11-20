package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/fake"
	"git.sr.ht/~mr_mattr/codetyper/internal/daemon"
	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

type notes struct {
	sent []inbox.Notification
	mu   sync.Mutex
}

func (n *notes) Notify(_ context.Context, msg *inbox.Notification) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.sent = append(n.sent, *msg)

	return nil
}

// first waits for the first notification.
func (n *notes) first(t *testing.T) inbox.Notification {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)

	for time.Now().Before(deadline) {
		if msg, ok := n.peek(); ok {
			return msg
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("no notification arrived")

	return inbox.Notification{}
}

func (n *notes) peek() (inbox.Notification, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if len(n.sent) == 0 {
		return inbox.Notification{}, false
	}

	return n.sent[0], true
}

func gitT(t *testing.T, dir string, args ...string) {
	t.Helper()

	env := append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test helper
	cmd.Dir = dir
	cmd.Env = env

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func newScheduler(t *testing.T, responses ...fake.Response) (*daemon.Scheduler, *store.Store, *notes) {
	t.Helper()

	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	gitT(t, root, "init", "-q", "-b", "main", seed)

	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gitT(t, seed, "add", "README.md")
	gitT(t, seed, "commit", "-q", "-m", "initial")

	remotes := filepath.Join(root, "remotes")
	gitT(t, root, "clone", "-q", "--bare", seed, filepath.Join(remotes, "proj.git"))

	s, err := store.Open(t.Context(), filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	wfDir := filepath.Join(root, "workflows")
	if err := os.MkdirAll(wfDir, 0o700); err != nil {
		t.Fatal(err)
	}

	wf := "name: w\nsteps:\n  - {name: a, kind: agent, prompt: p, output_schema: {type: object}}\n  - {name: c, kind: command, run: 'echo ok'}\n"
	if err := os.WriteFile(filepath.Join(wfDir, "w.yaml"), []byte(wf), 0o600); err != nil {
		t.Fatal(err)
	}

	n := &notes{}
	runner := &workflow.Runner{
		Store:  s,
		Agent:  fake.New(responses...),
		Loader: &workflow.Loader{Dir: wfDir},
		Repos:  &typer.Repos{Dir: filepath.Join(root, "repos"), RemoteTemplate: "file://" + remotes + "/{repo}.git"},
		Exec:   workflow.Host{},
		Levers: workflow.LeverPolicy{Defaults: workflow.Levers{Model: "m", BudgetUSD: 1, MaxTurns: 5}},
	}

	sc := &daemon.Scheduler{Store: s, Runner: runner, Notifier: n, InboxURL: "http://x/inbox", DefaultBudgetUSD: 2, CapBudgetUSD: 5, Poll: 20 * time.Millisecond, MaxRuns: 1}

	return sc, s, n
}

func okTurn(cost float64, output string) fake.Response {
	return fake.Response{Turn: &agent.Turn{Subtype: "success", CostUSD: cost, StructuredOutput: json.RawMessage(output)}}
}

func waitFor(t *testing.T, s *store.Store, id string, status store.RunStatus) *store.Run {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		r, err := s.GetRun(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}

		if r.Status == status {
			return r
		}

		if time.Now().After(deadline) {
			t.Fatalf("run %s is %s, want %s", id[:8], r.Status, status)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestSubmitAndRunNotifies(t *testing.T) {
	t.Parallel()

	sc, s, n := newScheduler(t, okTurn(0.25, `{"summary":"added the thing","open_questions":["keep the flag?"]}`))

	r, err := sc.Submit(t.Context(), &task.Task{Workflow: "w", Repo: "proj", Title: "Add thing", Limits: task.Limits{BudgetUSD: 9}})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	if r.Status != store.RunQueued || r.BudgetUSD != 5 || !strings.HasPrefix(r.Branch, "factory/add-thing-") {
		t.Errorf("submitted run = %+v", r)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- sc.Run(ctx) }()

	got := waitFor(t, s, r.ID, store.RunSucceeded)
	if got.CostUSD != 0.25 {
		t.Errorf("cost = %v", got.CostUSD)
	}

	first := n.first(t)

	cancel()
	<-done

	if first.Title != "codetyper: Add thing succeeded" {
		t.Fatalf("notification = %+v", first)
	}

	if !strings.Contains(first.Body, "$0.25") || !strings.Contains(first.Body, "added the thing") || !strings.Contains(first.Body, "? keep the flag?") {
		t.Errorf("body = %q", first.Body)
	}
}

func TestRecoversRunningRunsOnce(t *testing.T) {
	t.Parallel()

	sc, s, _ := newScheduler(t, okTurn(0.1, `{}`))

	r, err := sc.Submit(t.Context(), &task.Task{Workflow: "w", Repo: "proj", Title: "Crashed"})
	if err != nil {
		t.Fatal(err)
	}

	// A previous daemon died after starting the run.
	if err := s.UpdateRunStatus(t.Context(), r.ID, store.RunRunning, ""); err != nil {
		t.Fatal(err)
	}

	sc.Tick(t.Context())

	if got := waitFor(t, s, r.ID, store.RunSucceeded); got.Status != store.RunSucceeded {
		t.Errorf("run = %+v", got)
	}
}

func TestResumesParkedRunWhenAnswered(t *testing.T) {
	t.Parallel()

	sc, s, _ := newScheduler(t, okTurn(0.1, `{}`), okTurn(0.1, `{}`))
	sc.Runner.Inbox = &inbox.Inbox{Store: s, Notifier: inbox.LogNotifier{}, Wait: time.Second, Timeout: time.Hour}

	// Park a run on an ask step by hand: waiting step with a deferred question.
	r, err := sc.Submit(t.Context(), &task.Task{Workflow: "w", Repo: "proj", Title: "Parked"})
	if err != nil {
		t.Fatal(err)
	}

	if errUpd := s.UpdateRunStatus(t.Context(), r.ID, store.RunWaiting, ""); errUpd != nil {
		t.Fatal(errUpd)
	}

	st := &store.Step{ID: store.NewID(), RunID: r.ID, Idx: 0, Name: "a", Kind: store.StepAgent, Status: store.StepWaiting, SessionID: "sess"}
	if errStep := s.CreateStep(t.Context(), st); errStep != nil {
		t.Fatal(errStep)
	}

	q := &store.Question{ID: store.NewID(), RunID: r.ID, StepID: st.ID, Kind: store.QuestionAsk, TimeoutAt: time.Now().Add(time.Hour), Prompt: json.RawMessage(`{"question":"?"}`)}
	if errQ := s.CreateQuestion(t.Context(), q); errQ != nil {
		t.Fatal(errQ)
	}

	if errStamp := s.StampQuestion(t.Context(), q.ID, "deferred_at"); errStamp != nil {
		t.Fatal(errStamp)
	}

	// Unanswered: nothing happens.
	sc.Tick(t.Context())
	time.Sleep(50 * time.Millisecond)

	got, err := s.GetRun(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}

	if got.Status != store.RunWaiting {
		t.Fatalf("run resumed without an answer: %+v", got)
	}

	if err := s.AnswerQuestion(t.Context(), q.ID, json.RawMessage(`{"answer":"yes"}`)); err != nil {
		t.Fatal(err)
	}

	sc.Tick(t.Context())
	waitFor(t, s, r.ID, store.RunSucceeded)
}
