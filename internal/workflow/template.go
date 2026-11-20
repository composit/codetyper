package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
// that have finished so far (the latest attempt of each name wins).
func NewData(_ context.Context, r *store.Run, steps []store.Step) (*Data, error) {
	taskMap, err := toMap(r.Task)
	if err != nil {
		return nil, fmt.Errorf("task: %w", err)
	}

	d := &Data{
		Task: taskMap,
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

// Render executes a template source against the data. Missing keys are
// errors so a typo in a workflow fails the step instead of producing an
// empty command.
func Render(_ context.Context, name, src string, d *Data) (string, error) {
	tmpl, err := template.New(name).Option("missingkey=error").Parse(src)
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

// toMap round-trips a struct through JSON so templates address fields by
// their json names (.task.title, .task.references).
func toMap(v any) (map[string]any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding: %w", err)
	}

	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decoding: %w", err)
	}

	return m, nil
}
