package task_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/task"
)

const validYAML = `
workflow: implement-spec
repo: slowmonster
title: Stop notes edits being lost during sync
body: |
  Some markdown.
references: [docs/adr/0003-sync.md]
limits: { budget_usd: 10, max_turns: 200 }
levers: { model: opus, effort: high }
`

func TestParseValid(t *testing.T) {
	t.Parallel()

	got, err := task.Parse(t.Context(), []byte(validYAML))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.Workflow != "implement-spec" || got.Repo != "slowmonster" {
		t.Errorf("Parse = %+v", got)
	}

	if got.Limits.BudgetUSD != 10 || got.Limits.MaxTurns != 200 {
		t.Errorf("limits = %+v", got.Limits)
	}

	if got.Levers.Model != "opus" || got.Levers.Effort != "high" {
		t.Errorf("levers = %+v", got.Levers)
	}

	if len(got.References) != 1 || got.References[0] != "docs/adr/0003-sync.md" {
		t.Errorf("references = %v", got.References)
	}
}

func TestParseAcceptsJSON(t *testing.T) {
	t.Parallel()

	body := `{"workflow":"implement-spec","repo":"example","title":"x","body":"y"}`

	got, err := task.Parse(t.Context(), []byte(body))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.Repo != "example" {
		t.Errorf("repo = %q", got.Repo)
	}
}

func TestParseRejectsUnknownField(t *testing.T) {
	t.Parallel()

	_, err := task.Parse(t.Context(), []byte("workflow: w\nrepo: r\ntitle: t\nworkflw: typo\n"))
	if err == nil {
		t.Fatal("Parse with unknown field: want error, got nil")
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		want error
		in   task.Task
	}{
		{"missing workflow", task.ErrMissingWorkflow, task.Task{Repo: "r", Title: "t"}},
		{"missing repo", task.ErrMissingRepo, task.Task{Workflow: "w", Title: "t"}},
		{"missing title", task.ErrMissingTitle, task.Task{Workflow: "w", Repo: "r"}},
		{"repo with slash", task.ErrBadRepo, task.Task{Workflow: "w", Repo: "a/b", Title: "t"}},
		{"repo dotdot", task.ErrBadRepo, task.Task{Workflow: "w", Repo: "..", Title: "t"}},
		{"branch dotdot", task.ErrBadBranch, task.Task{Workflow: "w", Repo: "r", Title: "t", Branch: "a..b"}},
		{"branch leading dash", task.ErrBadBranch, task.Task{Workflow: "w", Repo: "r", Title: "t", Branch: "-x"}},
		{"base with space", task.ErrBadBranch, task.Task{Workflow: "w", Repo: "r", Title: "t", Base: "a b"}},
		{"absolute reference", task.ErrBadReference, task.Task{Workflow: "w", Repo: "r", Title: "t", References: []string{"/etc/passwd"}}},
		{"escaping reference", task.ErrBadReference, task.Task{Workflow: "w", Repo: "r", Title: "t", References: []string{"../x"}}},
		{"negative budget", task.ErrNegativeLimit, task.Task{Workflow: "w", Repo: "r", Title: "t", Limits: task.Limits{BudgetUSD: -1}}},
		{"ok", nil, task.Task{Workflow: "w", Repo: "r", Title: "t", Branch: "feature/x", References: []string{"docs/a.md"}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.in.Validate(t.Context())
			if !errors.Is(err, tc.want) {
				t.Errorf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestApplyDefaults(t *testing.T) {
	t.Parallel()

	tk := task.Task{Workflow: "w", Repo: "r", Title: "Stop notes edits being lost during sync!"}
	tk.ApplyDefaults(t.Context(), "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")

	if tk.Base != "main" {
		t.Errorf("base = %q", tk.Base)
	}

	if want := "factory/stop-notes-edits-being-lost-during-sync-0193a1b2"; tk.Branch != want {
		t.Errorf("branch = %q, want %q", tk.Branch, want)
	}

	explicit := task.Task{Workflow: "w", Repo: "r", Title: "t", Base: "staging", Branch: "mine"}
	explicit.ApplyDefaults(t.Context(), "abc")

	if explicit.Base != "staging" || explicit.Branch != "mine" {
		t.Errorf("explicit values overwritten: %+v", explicit)
	}
}

func TestSlug(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"Hello, World":    "hello-world",
		"  --weird--  ":   "weird",
		"!!!":             "task",
		"ÜBER cool stuff": "ber-cool-stuff",
		"a very long title that goes on and on and on and on forever": "a-very-long-title-that-goes-on-and-on-an",
	}

	for in, want := range cases {
		if got := task.Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "task.yaml")
	if err := os.WriteFile(path, []byte(validYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := task.Load(t.Context(), path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got.Title == "" {
		t.Error("Load returned empty title")
	}

	if _, err := task.Load(t.Context(), filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("Load missing file: want error")
	}
}
