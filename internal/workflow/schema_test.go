package workflow_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

func TestEmbeddedImplementSpecParses(t *testing.T) {
	t.Parallel()

	l := &workflow.Loader{}

	w, raw, err := l.Load(t.Context(), "implement-spec")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if len(raw) == 0 || w.Name != "implement-spec" || len(w.Steps) != 4 {
		t.Fatalf("workflow = %+v", w)
	}

	if w.Index("commit") != 2 || w.Index("nope") != -1 {
		t.Errorf("Index wrong")
	}
}

func TestEmbeddedImplementSpecSteps(t *testing.T) {
	t.Parallel()

	w, _, err := (&workflow.Loader{}).Load(t.Context(), "implement-spec")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	implement := w.Step("implement")
	if implement == nil || implement.Kind != store.StepAgent {
		t.Fatalf("implement step = %+v", implement)
	}

	if schema, errSchema := implement.Schema(); errSchema != nil || len(schema) == 0 {
		t.Errorf("Schema = %s, %v", schema, errSchema)
	}

	verify := w.Step("verify")
	if verify == nil || verify.OnFail == nil || verify.OnFail.ResumeStep != "implement" || verify.CommandTimeout() != 20*time.Minute {
		t.Errorf("verify step = %+v", verify)
	}
}

func TestEmbeddedImplementSpecPushMounts(t *testing.T) {
	t.Parallel()

	w, _, err := (&workflow.Loader{}).Load(t.Context(), "implement-spec")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	push := w.Step("push")
	if push == nil {
		t.Fatal("no push step")
	}

	if sets, errSets := push.MountSets(t.Context()); errSets != nil || len(sets) != 2 || sets[1] != typer.MountSSHKey {
		t.Errorf("push mounts = %v, %v", sets, errSets)
	}
}

func TestLoaderDirOverridesEmbedded(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	override := "name: implement-spec\nsteps:\n  - name: only\n    kind: command\n    run: 'true'\n"

	if err := os.WriteFile(filepath.Join(dir, "implement-spec.yaml"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}

	l := &workflow.Loader{Dir: dir}

	w, _, err := l.Load(t.Context(), "implement-spec")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if len(w.Steps) != 1 || w.Steps[0].Name != "only" {
		t.Errorf("override not used: %+v", w)
	}

	if _, _, err := l.Load(t.Context(), "does-not-exist"); !errors.Is(err, workflow.ErrUnknownWorkflow) {
		t.Errorf("Load(unknown) = %v", err)
	}

	if _, _, err := l.Load(t.Context(), "../etc/passwd"); !errors.Is(err, workflow.ErrUnknownWorkflow) {
		t.Errorf("Load(path) = %v", err)
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		want error
		name string
		yaml string
	}{
		{workflow.ErrNoName, "no name", "steps: [{name: a, kind: command, run: 'true'}]"},
		{workflow.ErrNoSteps, "no steps", "name: w"},
		{workflow.ErrStepName, "dup names", "name: w\nsteps: [{name: a, kind: command, run: x}, {name: a, kind: command, run: y}]"},
		{workflow.ErrStepKind, "bad kind", "name: w\nsteps: [{name: a, kind: shell, run: x}]"},
		{workflow.ErrStepPrompt, "agent no prompt", "name: w\nsteps: [{name: a, kind: agent}]"},
		{workflow.ErrStepRun, "command no run", "name: w\nsteps: [{name: a, kind: command}]"},
		{workflow.ErrAgentSSHKey, "agent sshkey", "name: w\nsteps: [{name: a, kind: agent, prompt: p, mounts: [repo, sshkey]}]"},
		{typer.ErrUnknownMountSet, "bad mount", "name: w\nsteps: [{name: a, kind: command, run: x, mounts: [home]}]"},
		{workflow.ErrOnFailTarget, "on_fail later step", "name: w\nsteps: [{name: v, kind: command, run: x, on_fail: {resume_step: a, max_attempts: 2}}, {name: a, kind: agent, prompt: p}]"},
		{workflow.ErrOnFailTarget, "on_fail command target", "name: w\nsteps: [{name: c, kind: command, run: x}, {name: v, kind: command, run: y, on_fail: {resume_step: c, max_attempts: 2}}]"},
		{workflow.ErrOnFailAttempts, "on_fail attempts", "name: w\nsteps: [{name: a, kind: agent, prompt: p}, {name: v, kind: command, run: y, on_fail: {resume_step: a, max_attempts: 0}}]"},
		{workflow.ErrTemplate, "bad template", "name: w\nsteps: [{name: a, kind: command, run: '{{ .run.branch '}]"},
		{workflow.ErrRunUsesSteps, "run templates step output", "name: w\nsteps: [{name: a, kind: agent, prompt: p}, {name: c, kind: command, run: 'echo {{ .steps.a.output }}'}]"},
		{nil, "unknown field", "name: w\nstepz: []"},
		{nil, "ok", "name: w\nsteps: [{name: a, kind: agent, prompt: p}, {name: v, kind: command, run: 'just test', on_fail: {resume_step: a, max_attempts: 2}}, {name: q, kind: ask, prompt: 'ok?', options: [yes, no]}]"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := workflow.Parse(t.Context(), []byte(tc.yaml))

			switch {
			case tc.name == "unknown field" || tc.name == "ok":
				if (err == nil) != (tc.name == "ok") {
					t.Errorf("Parse = %v", err)
				}
			case !errors.Is(err, tc.want):
				t.Errorf("Parse = %v, want %v", err, tc.want)
			}
		})
	}
}
