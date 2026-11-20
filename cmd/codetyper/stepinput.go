package main

import (
	"encoding/json"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
)

// stepInput is what gets stored as a step's input: the resolved levers and
// the prompt, so later analysis can group by them without re-deriving
// precedence. Secrets in Env are never stored.
type stepInput struct {
	Model          string   `json:"model,omitempty"`
	Effort         string   `json:"effort,omitempty"`
	Prompt         string   `json:"prompt"`
	PermissionTool string   `json:"permission_tool,omitempty"`
	AllowedTools   []string `json:"allowed_tools,omitempty"`
	BudgetUSD      float64  `json:"budget_usd,omitempty"`
	MaxTurns       int      `json:"max_turns,omitempty"`
	Resume         bool     `json:"resume,omitempty"`
	HasSchema      bool     `json:"has_schema,omitempty"`
}

func newStepInput(spec *agent.Spec) json.RawMessage {
	in := stepInput{
		Model:          spec.Model,
		Effort:         spec.Effort,
		Prompt:         spec.Prompt,
		PermissionTool: spec.PermissionTool,
		AllowedTools:   spec.AllowedTools,
		BudgetUSD:      spec.BudgetUSD,
		MaxTurns:       spec.MaxTurns,
		Resume:         spec.Resume,
		HasSchema:      len(spec.JSONSchema) > 0,
	}

	data, err := json.Marshal(in)
	if err != nil {
		// Only strings and numbers: cannot fail.
		return json.RawMessage(`{}`)
	}

	return data
}

func jsonString(s string) json.RawMessage {
	data, err := json.Marshal(s)
	if err != nil {
		return json.RawMessage(`""`)
	}

	return data
}
