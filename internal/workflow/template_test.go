package workflow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

func sampleRun() *store.Run {
	return &store.Run{
		ID:       "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b",
		Repo:     "example",
		Base:     "main",
		Branch:   "factory/exports-0193a1b2",
		Worktree: "/home/user/repos/example/trees/factory/exports-0193a1b2",
		Task: task.Task{
			Workflow:   "implement-spec",
			Repo:       "example",
			Title:      "Nightly CSV export",
			Body:       "## AC-001\nGIVEN ...",
			References: []string{"docs/adr/0001.md", "docs/adr/0002.md"},
		},
	}
}

func TestRenderTaskAndRun(t *testing.T) {
	t.Parallel()

	d, err := workflow.NewData(t.Context(), sampleRun(), nil)
	if err != nil {
		t.Fatalf("NewData: %v", err)
	}

	src := "# {{ .task.title }} on {{ .run.branch }}\n{{ .task.body }}\nRead CLAUDE.md{{ range .task.references }}, then {{ . }}{{ end }}."

	got, err := workflow.Render(t.Context(), "prompt", src, d)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	want := "# Nightly CSV export on factory/exports-0193a1b2\n## AC-001\nGIVEN ...\nRead CLAUDE.md, then docs/adr/0001.md, then docs/adr/0002.md."
	if got != want {
		t.Errorf("Render =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderTaskWithoutOptionalFields(t *testing.T) {
	t.Parallel()

	r := sampleRun()
	r.Task.References = nil
	r.Task.Branch = ""

	d, err := workflow.NewData(t.Context(), r, nil)
	if err != nil {
		t.Fatalf("NewData: %v", err)
	}

	got, err := workflow.Render(t.Context(), "prompt", "Read CLAUDE.md{{ range .task.references }}, then {{ . }}{{ end }}. model={{ .task.levers.model }} budget={{ .task.limits.budget_usd }} branch={{ .task.branch }}", d)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	if got != "Read CLAUDE.md. model= budget=0 branch=" {
		t.Errorf("Render = %q", got)
	}

	// The embedded workflow's implement prompt must render for such a task.
	w, _, err := (&workflow.Loader{}).Load(t.Context(), "implement-spec")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if _, err := workflow.Render(t.Context(), "implement", w.Steps[0].Prompt, d); err != nil {
		t.Errorf("implement prompt without references: %v", err)
	}
}

func TestRenderStepOutputs(t *testing.T) {
	t.Parallel()

	steps := []store.Step{
		{Name: "implement", Status: store.StepFailed, OutputJSON: json.RawMessage(`{"commit_message":"old"}`)},
		{Name: "implement", Status: store.StepSucceeded, OutputJSON: json.RawMessage(`{"commit_message":"feat: export\n\nbody","summary":"did it"}`)},
		{Name: "verify", Status: store.StepSucceeded, OutputJSON: json.RawMessage(`"all green"`)},
		{Name: "note", Status: store.StepSucceeded, OutputJSON: json.RawMessage(`not json`)},
	}

	d, err := workflow.NewData(t.Context(), sampleRun(), steps)
	if err != nil {
		t.Fatalf("NewData: %v", err)
	}

	got, err := workflow.Render(t.Context(), "prompt", "{{ .steps.implement.output.commit_message }}|{{ .steps.verify.output }}|{{ .steps.note.output }}", d)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	if got != "feat: export\n\nbody|all green|not json" {
		t.Errorf("Render = %q", got)
	}

	quoted, err := workflow.Render(t.Context(), "run", "echo {{ .task.title | shquote }}", d)
	if err != nil || quoted != "echo 'Nightly CSV export'" {
		t.Errorf("shquote = %q, %v", quoted, err)
	}
}

func TestStepEnv(t *testing.T) {
	t.Parallel()

	steps := []store.Step{
		{Name: "implement", Status: store.StepSucceeded, OutputJSON: json.RawMessage(`{"commit_message":"feat: export\n\nbody","summary":"did it"}`)},
		{Name: "verify", Status: store.StepSucceeded, OutputJSON: json.RawMessage(`"all green"`)},
		{Name: "note", Status: store.StepSucceeded, OutputJSON: json.RawMessage(`not json`)},
	}

	d, err := workflow.NewData(t.Context(), sampleRun(), steps)
	if err != nil {
		t.Fatalf("NewData: %v", err)
	}

	env := strings.Join(workflow.StepEnv(t.Context(), d), "\n")

	for _, want := range []string{
		"RUN_BRANCH=factory/exports-0193a1b2",
		"TASK_TITLE=Nightly CSV export",
		"STEP_IMPLEMENT_COMMIT_MESSAGE=feat: export\n\nbody",
		"STEP_IMPLEMENT_SUMMARY=did it",
		`STEP_IMPLEMENT_OUTPUT={"commit_message":"feat: export\n\nbody","summary":"did it"}`,
		"STEP_VERIFY_TEXT=all green",
		"STEP_NOTE_TEXT=not json",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("StepEnv missing %q in:\n%s", want, env)
		}
	}

	quoted, err := workflow.Render(t.Context(), "run", "echo {{ .task.title | shquote }}", d)
	if err != nil || quoted != "echo 'Nightly CSV export'" {
		t.Errorf("shquote = %q, %v", quoted, err)
	}

	_, err = workflow.Render(t.Context(), "run", "{{ .steps.implement.output.missing }}", d)
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("missing key should fail: %v", err)
	}

	if _, err := workflow.Render(t.Context(), "run", "{{ .steps.nope.output }}", d); err == nil {
		t.Error("unknown step should fail")
	}
}
