package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"text/template"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// Data is what step templates see:
//
//	.task   the task (title, body, references, ...)
//	.run    id, repo, base, branch, worktree
//	.steps  earlier steps by name, each with .output (parsed JSON or text)
type Data struct {
	Task  map[string]any            `json:"task"`
	Run   map[string]any            `json:"run"`
	Steps map[string]map[string]any `json:"steps"`
}

// NewData builds the template data for a run from its record and the steps
// that have finished so far (the latest attempt of each name wins). Every
// task key is present even when empty, because missing keys are template
// errors and a task without references is the common case.
func NewData(_ context.Context, r *store.Run, steps []store.Step) (*Data, error) {
	refs := r.Task.References
	if refs == nil {
		refs = []string{}
	}

	d := &Data{
		Task: map[string]any{
			"workflow":   r.Task.Workflow,
			"repo":       r.Task.Repo,
			"base":       r.Task.Base,
			"branch":     r.Task.Branch,
			"title":      r.Task.Title,
			"body":       r.Task.Body,
			"references": refs,
			"limits":     map[string]any{"budget_usd": r.Task.Limits.BudgetUSD, "max_turns": r.Task.Limits.MaxTurns},
			"levers":     map[string]any{"model": r.Task.Levers.Model, "effort": r.Task.Levers.Effort},
		},
		Run: map[string]any{
			"id":       r.ID,
			"repo":     r.Repo,
			"base":     r.Base,
			"branch":   r.Branch,
			"worktree": r.Worktree,
			"title":    r.Task.Title,
		},
		Steps: make(map[string]map[string]any),
	}

	for i := range steps {
		st := &steps[i]
		if st.Status != store.StepSucceeded {
			continue
		}

		d.Steps[st.Name] = map[string]any{"output": parseOutput(st.OutputJSON), "status": string(st.Status)}
	}

	return d, nil
}

// templateFuncs are the helpers templates may call. shquote wraps a value in
// POSIX single quotes for the rare run: template that must inline a value.
func templateFuncs() template.FuncMap {
	return template.FuncMap{"shquote": shquote}
}

// Render executes a template source against the data. Missing keys are
// errors so a typo in a workflow fails the step instead of producing an
// empty command.
func Render(_ context.Context, name, src string, d *Data) (string, error) {
	tmpl, err := template.New(name).Funcs(templateFuncs()).Option("missingkey=error").Parse(src)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrTemplate, name, err)
	}

	// A map, not the struct: templates address fields by their lowercase
	// names (.task.title), which is how the YAML reads.
	scope := map[string]any{"task": d.Task, "run": d.Run, "steps": d.Steps}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, scope); err != nil {
		return "", fmt.Errorf("rendering %s: %w", name, err)
	}

	return buf.String(), nil
}

// shquote single-quotes s for a POSIX shell.
func shquote(v any) string {
	return "'" + strings.ReplaceAll(fmt.Sprint(v), "'", `'\''`) + "'"
}

// StepEnv renders the run and the finished steps' outputs as environment
// variables for command steps: RUN_ID, RUN_REPO, RUN_BASE, RUN_BRANCH,
// RUN_WORKTREE, TASK_TITLE, and for every step STEP_<NAME>_OUTPUT (the JSON)
// plus STEP_<NAME>_<FIELD> for each scalar field of an object output. Shell
// scripts read agent output from these, never from the template, so output
// can never become shell source.
func StepEnv(_ context.Context, d *Data) []string {
	env := []string{
		"RUN_ID=" + str(d.Run["id"]),
		"RUN_REPO=" + str(d.Run["repo"]),
		"RUN_BASE=" + str(d.Run["base"]),
		"RUN_BRANCH=" + str(d.Run["branch"]),
		"RUN_WORKTREE=" + str(d.Run["worktree"]),
		"TASK_TITLE=" + str(d.Task["title"]),
	}

	names := make([]string, 0, len(d.Steps))
	for name := range d.Steps {
		names = append(names, name)
	}

	sort.Strings(names)

	for _, name := range names {
		prefix := "STEP_" + envName(name)
		output := d.Steps[name]["output"]

		raw, err := json.Marshal(output)
		if err == nil {
			env = append(env, prefix+"_OUTPUT="+string(raw))
		}

		fields, ok := output.(map[string]any)
		if !ok {
			env = append(env, prefix+"_TEXT="+str(output))

			continue
		}

		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}

		sort.Strings(keys)

		for _, k := range keys {
			switch v := fields[k].(type) {
			case string, float64, bool, nil:
				env = append(env, prefix+"_"+envName(k)+"="+str(v))
			default:
				// Nested values stay in _OUTPUT as JSON.
			}
		}
	}

	return env
}

// envName uppercases and replaces anything but letters and digits with _.
func envName(s string) string {
	var b strings.Builder

	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}

	return b.String()
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		return fmt.Sprint(t)
	}
}

// parseOutput turns a step's stored output into template data: a JSON
// object becomes a map, anything else is kept as text.
func parseOutput(raw json.RawMessage) any {
	if len(raw) == 0 {
		return ""
	}

	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}

	return v
}
