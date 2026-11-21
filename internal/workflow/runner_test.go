package workflow_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/fake"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

// env is a complete factory for one test: store, a local "remote", a
// workflows directory, a fake agent and a host-mode runner.
type env struct {
	store  *store.Store
	repos  *typer.Repos
	agent  *fake.Agent
	runner *workflow.Runner
	wfDir  string
}

func gitT(t *testing.T, dir string, args ...string) {
	t.Helper()

	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test helper running git
	cmd.Dir = dir
	cmd.Env = env

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func newEnv(t *testing.T, responses ...fake.Response) *env {
	t.Helper()

	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	gitT(t, root, "init", "-q", "-b", "main", seed)

	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gitT(t, seed, "add", "README.md")
	gitT(t, seed, "commit", "-q", "-m", "initial")

	remotes := filepath.Join(root, "remotes")
	gitT(t, root, "clone", "-q", "--bare", seed, filepath.Join(remotes, "proj.git"))

	s, err := store.Open(t.Context(), filepath.Join(root, "codetyper.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	e := &env{
		store: s,
		repos: &typer.Repos{Dir: filepath.Join(root, "repos"), RemoteTemplate: "file://" + remotes + "/{repo}.git"},
		agent: fake.New(responses...),
		wfDir: filepath.Join(root, "workflows"),
	}

	if err := os.MkdirAll(e.wfDir, 0o700); err != nil {
		t.Fatal(err)
	}

	e.runner = &workflow.Runner{
		Store:  s,
		Agent:  e.agent,
		Loader: &workflow.Loader{Dir: e.wfDir},
		Repos:  e.repos,
		Exec:   workflow.Host{},
		Env:    map[string]string{"FACTORY": "1"},
		Levers: workflow.LeverPolicy{
			Defaults: workflow.Levers{Model: "sonnet", Effort: "medium", BudgetUSD: 5, MaxTurns: 50},
			Caps:     workflow.Levers{BudgetUSD: 20, MaxTurns: 400},
		},
	}

	return e
}

func (e *env) workflow(t *testing.T, name, yaml string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(e.wfDir, name+".yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *env) newRun(t *testing.T, wf string, budget float64) *store.Run {
	t.Helper()

	id := store.NewID()
	tk := task.Task{Workflow: wf, Repo: "proj", Title: "Export things", Body: "body", Levers: task.Levers{Model: "opus"}}
	tk.ApplyDefaults(t.Context(), id)

	r := &store.Run{ID: id, Workflow: wf, Repo: "proj", Base: tk.Base, Branch: tk.Branch, Task: tk, BudgetUSD: budget}
	if err := e.store.CreateRun(t.Context(), r); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	return r
}

func (e *env) steps(t *testing.T, runID string) []string {
	t.Helper()

	steps, err := e.store.ListSteps(t.Context(), runID)
	if err != nil {
		t.Fatalf("ListSteps: %v", err)
	}

	out := make([]string, 0, len(steps))
	for i := range steps {
		out = append(out, steps[i].Name+"#"+itoa(steps[i].Attempt)+":"+string(steps[i].Status))
	}

	return out
}

func (e *env) run(t *testing.T, id string) *store.Run {
	t.Helper()

	r, err := e.store.GetRun(t.Context(), id)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}

	return r
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

func ok(cost float64, output string) fake.Response {
	return fake.Response{Turn: &agent.Turn{Subtype: "success", CostUSD: cost, NumTurns: 2, StructuredOutput: json.RawMessage(output)}}
}

const happyWorkflow = `
name: happy
defaults: { effort: high, budget_usd: 3 }
steps:
  - name: implement
    kind: agent
    prompt: "Do {{ .task.title }} on {{ .run.branch }}"
    allow: ["Bash(just *)"]
    output_schema: { type: object, properties: { commit_message: { type: string } } }
  - name: verify
    kind: command
    run: test -f README.md && echo verified
  - name: commit
    kind: command
    run: "printf '%s' \"$STEP_IMPLEMENT_COMMIT_MESSAGE\" > msg.txt && git add msg.txt && git -c commit.gpgsign=false -c user.name=t -c user.email=t@example.com commit -q -m \"$STEP_IMPLEMENT_COMMIT_MESSAGE\" && test \"$RUN_BRANCH\" = \"$(git rev-parse --abbrev-ref HEAD)\""
`

func happyRun(t *testing.T) (*env, *store.Run) {
	t.Helper()

	e := newEnv(t, ok(0.5, `{"commit_message":"feat: export"}`))
	e.workflow(t, "happy", happyWorkflow)
	r := e.newRun(t, "happy", 10)

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}

	got := e.run(t, r.ID)

	return e, got
}

func TestRunHappyPath(t *testing.T) {
	t.Parallel()

	e, got := happyRun(t)

	if got.Status != store.RunSucceeded || got.CostUSD != 0.5 || got.Worktree == "" || got.WorkflowYAML == "" {
		t.Errorf("run = %+v", got)
	}

	want := []string{"implement#1:succeeded", "verify#1:succeeded", "commit#1:succeeded"}
	if steps := e.steps(t, got.ID); strings.Join(steps, ",") != strings.Join(want, ",") {
		t.Errorf("steps = %v, want %v", steps, want)
	}

	msg, err := os.ReadFile(filepath.Join(got.Worktree, "msg.txt"))
	if err != nil || string(msg) != "feat: export" {
		t.Errorf("msg.txt = %q, %v", msg, err)
	}
}

func TestRunHappyPathAgentSpec(t *testing.T) {
	t.Parallel()

	e, got := happyRun(t)

	specs := e.agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("agent calls = %d", len(specs))
	}

	spec := specs[0]
	if spec.Prompt != "Do Export things on "+got.Branch || spec.Resume || spec.WorkDir != got.Worktree {
		t.Errorf("spec = %+v", spec)
	}

	if spec.Model != "opus" || spec.Effort != "high" || spec.BudgetUSD != 3 || spec.MaxTurns != 50 {
		t.Errorf("levers = model %s effort %s budget %v turns %d", spec.Model, spec.Effort, spec.BudgetUSD, spec.MaxTurns)
	}

	assertSpecDetails(t, &spec, got.Branch)
}

func assertSpecDetails(t *testing.T, spec *agent.Spec, branch string) {
	t.Helper()

	if len(spec.JSONSchema) == 0 || spec.Env["FACTORY"] != "1" || !strings.Contains(spec.AppendSystemPrompt, branch) {
		t.Errorf("spec details = %+v", spec)
	}

	if spec.AllowedTools[0] != "mcp__codetyper__ask_user" || spec.AllowedTools[1] != "Bash(just *)" || spec.DisallowedTools[0] != "AskUserQuestion" {
		t.Errorf("tools = %v / %v", spec.AllowedTools, spec.DisallowedTools)
	}
}

func TestRunRecordsCommandOutput(t *testing.T) {
	t.Parallel()

	e, got := happyRun(t)

	events, err := e.store.ListEvents(t.Context(), got.ID, 0, 0)
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %d, %v", len(events), err)
	}

	for _, ev := range events {
		if ev.Kind == "stdout" && ev.Payload == "verified" {
			return
		}
	}

	t.Error("command stdout was not recorded as an event")
}

const retryWorkflow = `
name: retry
steps:
  - name: implement
    kind: agent
    prompt: p
  - name: verify
    kind: command
    run: "test -f .attempted || { touch .attempted; echo first failure >&2; false; }"
    on_fail: { resume_step: implement, max_attempts: 2 }
  - name: done
    kind: command
    run: "true"
`

func TestRunOnFailResumesAgentThenRetries(t *testing.T) {
	t.Parallel()

	// The resumed turn reports the session's running total ($0.3), of
	// which $0.1 was already charged to the first attempt.
	e := newEnv(t, ok(0.1, `{}`), ok(0.3, `{}`))
	e.workflow(t, "retry", retryWorkflow)
	r := e.newRun(t, "retry", 10)

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunSucceeded || got.CostUSD < 0.29 || got.CostUSD > 0.31 {
		t.Errorf("run = %+v", got)
	}

	want := "implement#1:succeeded,verify#1:failed,implement#2:succeeded,verify#2:succeeded,done#1:succeeded"
	if steps := e.steps(t, r.ID); strings.Join(steps, ",") != want {
		t.Errorf("steps = %v", steps)
	}

	assertAttemptCosts(t, e, r.ID)
	assertResumeSpec(t, e.agent.Specs())
}

// assertAttemptCosts checks that the resumed attempt was charged only the
// increase over the first one.
func assertAttemptCosts(t *testing.T, e *env, runID string) {
	t.Helper()

	steps, err := e.store.ListSteps(t.Context(), runID)
	if err != nil || len(steps) < 3 {
		t.Fatalf("ListSteps = %d steps, %v", len(steps), err)
	}

	first, resumed := steps[0].CostUSD, steps[2].CostUSD
	if first != 0.1 || resumed < 0.19 || resumed > 0.21 {
		t.Errorf("attempt costs = %v / %v, want 0.1 / 0.2", first, resumed)
	}
}

func assertResumeSpec(t *testing.T, specs []agent.Spec) {
	t.Helper()

	if len(specs) != 2 || !specs[1].Resume || specs[1].SessionID != specs[0].SessionID {
		t.Fatalf("resume spec wrong: %+v", specs)
	}

	if !strings.Contains(specs[1].Prompt, `"verify" step failed`) || !strings.Contains(specs[1].Prompt, "first failure") {
		t.Errorf("resume prompt = %q", specs[1].Prompt)
	}
}

func TestRunOnFailExhausted(t *testing.T) {
	t.Parallel()

	e := newEnv(t, ok(0.1, `{}`), ok(0.1, `{}`), ok(0.1, `{}`))
	e.workflow(t, "retry", strings.Replace(retryWorkflow, `"test -f .attempted || { touch .attempted; echo first failure >&2; false; }"`, `"echo nope >&2; false"`, 1))
	r := e.newRun(t, "retry", 10)

	err := e.runner.Run(t.Context(), r.ID)
	if !errors.Is(err, workflow.ErrStepFailed) || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("Run = %v, want ErrStepFailed for verify", err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunFailed || !strings.Contains(got.Error, "verify") {
		t.Errorf("run = %+v", got)
	}

	want := "implement#1:succeeded,verify#1:failed,implement#2:succeeded,verify#2:failed"
	if steps := e.steps(t, r.ID); strings.Join(steps, ",") != want {
		t.Errorf("steps = %v", steps)
	}

	if e.agent.Calls() != 2 {
		t.Errorf("agent calls = %d, want 2", e.agent.Calls())
	}
}

func TestRunBudgetExhausted(t *testing.T) {
	t.Parallel()

	e := newEnv(t, ok(0.98, `{}`), ok(0.1, `{}`))
	e.workflow(t, "two", "name: two\nsteps:\n  - {name: a, kind: agent, prompt: p}\n  - {name: b, kind: agent, prompt: q}\n")
	r := e.newRun(t, "two", 1)

	err := e.runner.Run(t.Context(), r.ID)
	if !errors.Is(err, workflow.ErrBudgetExhausted) {
		t.Fatalf("Run = %v, want ErrBudgetExhausted", err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunFailed || e.agent.Calls() != 1 {
		t.Errorf("run = %+v, calls = %d", got, e.agent.Calls())
	}
}

func TestRunResumesAfterRestart(t *testing.T) {
	t.Parallel()

	e := newEnv(t, ok(0.3, `{"commit_message":"resumed"}`))
	e.workflow(t, "happy", happyWorkflow)
	r := e.newRun(t, "happy", 10)

	// Simulate a daemon that died while the agent step was running.
	if err := e.store.UpdateRunStatus(t.Context(), r.ID, store.RunRunning, ""); err != nil {
		t.Fatal(err)
	}

	crashed := &store.Step{ID: store.NewID(), RunID: r.ID, Idx: 0, Name: "implement", Kind: store.StepAgent, SessionID: "sess-old"}
	if err := e.store.CreateStep(t.Context(), crashed); err != nil {
		t.Fatal(err)
	}

	if err := e.runner.Run(t.Context(), r.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}

	want := "implement#1:running,implement#2:succeeded,verify#1:succeeded,commit#1:succeeded"
	if steps := e.steps(t, r.ID); strings.Join(steps, ",") != want {
		t.Errorf("steps = %v", steps)
	}

	spec := e.agent.Specs()[0]
	if !spec.Resume || spec.SessionID != "sess-old" || !strings.Contains(spec.Prompt, "restarted") {
		t.Errorf("resume spec = %+v", spec)
	}

	if got := e.run(t, r.ID); got.Status != store.RunSucceeded {
		t.Errorf("run = %+v", got)
	}
}

func TestRunTemplateErrorFailsStep(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.workflow(t, "bad", "name: bad\nsteps:\n  - {name: c, kind: command, run: 'echo {{ .run.nonexistent }}'}\n")
	r := e.newRun(t, "bad", 10)

	if err := e.runner.Run(t.Context(), r.ID); !errors.Is(err, workflow.ErrStepFailed) {
		t.Fatalf("Run = %v", err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunFailed || !strings.Contains(got.Error, "nonexistent") {
		t.Errorf("run = %+v", got)
	}
}

func TestRunDailyCapRequeues(t *testing.T) {
	t.Parallel()

	e := newEnv(t, ok(0.5, `{}`))
	e.workflow(t, "one", "name: one\nsteps:\n  - {name: a, kind: agent, prompt: p}\n")
	e.runner.DailyCapUSD = 0.01

	earlier := e.newRun(t, "one", 10)
	spent := &store.Step{ID: store.NewID(), RunID: earlier.ID, Name: "a", Kind: store.StepAgent, Status: store.StepSucceeded, CostUSD: 0.02, StartedAt: time.Now()}

	if err := e.store.CreateStep(t.Context(), spent); err != nil {
		t.Fatal(err)
	}

	r := e.newRun(t, "one", 10)

	if err := e.runner.Run(t.Context(), r.ID); !errors.Is(err, workflow.ErrDailyCap) {
		t.Fatalf("Run = %v, want ErrDailyCap", err)
	}

	if got := e.run(t, r.ID); got.Status != store.RunQueued || e.agent.Calls() != 0 {
		t.Errorf("run = %+v, calls = %d", got, e.agent.Calls())
	}
}

func TestRunTerminalIsRejected(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.workflow(t, "one", "name: one\nsteps:\n  - {name: a, kind: command, run: 'true'}\n")
	r := e.newRun(t, "one", 10)

	if err := e.store.UpdateRunStatus(t.Context(), r.ID, store.RunCanceled, ""); err != nil {
		t.Fatal(err)
	}

	if err := e.runner.Run(t.Context(), r.ID); !errors.Is(err, workflow.ErrRunTerminal) {
		t.Errorf("Run = %v, want ErrRunTerminal", err)
	}
}
