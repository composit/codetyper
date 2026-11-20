// Package workflow defines the YAML workflow files, validates and templates
// them, and runs them: the Runner walks a run through its steps, one
// container per step, and records everything in the store.
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

// Validation errors.
var (
	ErrNoName         = errors.New("workflow: name is required")
	ErrNoSteps        = errors.New("workflow: at least one step is required")
	ErrStepName       = errors.New("workflow: step needs a unique name")
	ErrStepKind       = errors.New("workflow: unknown step kind")
	ErrStepPrompt     = errors.New("workflow: agent and ask steps need a prompt")
	ErrStepRun        = errors.New("workflow: command steps need run")
	ErrAgentSSHKey    = errors.New("workflow: agent steps may not mount sshkey")
	ErrOnFailTarget   = errors.New("workflow: on_fail.resume_step must name an earlier agent step")
	ErrOnFailAttempts = errors.New("workflow: on_fail.max_attempts must be at least 1")
	ErrTemplate       = errors.New("workflow: template does not parse")
	ErrSchema         = errors.New("workflow: output_schema is not valid JSON")
	ErrRunUsesSteps   = errors.New("workflow: run must not template step outputs; read $STEP_<NAME>_<FIELD> instead")
)

// stepsRef matches a template reference to step outputs.
var stepsRef = regexp.MustCompile(`\.steps\b`)

// DefaultCommandTimeout bounds a command step that does not set one.
const DefaultCommandTimeout = 30 * time.Minute

// Workflow is one YAML file.
type Workflow struct {
	Name     string   `yaml:"name"`
	Steps    []Step   `yaml:"steps"`
	Defaults Defaults `yaml:"defaults"`
}

// Defaults are the workflow's lever values, between the factory's defaults
// and the task's levers in precedence.
type Defaults struct {
	Model     string  `yaml:"model"`
	Effort    string  `yaml:"effort"`
	BudgetUSD float64 `yaml:"budget_usd"`
	MaxTurns  int     `yaml:"max_turns"`
}

// Step is one step of a workflow. Prompt (agent, ask) and Run (command) are
// Go text/template sources over the run's data.
type Step struct {
	OutputSchema any            `yaml:"output_schema"`
	OnFail       *OnFail        `yaml:"on_fail"`
	Name         string         `yaml:"name"`
	Kind         store.StepKind `yaml:"kind"`
	Prompt       string         `yaml:"prompt"`
	Run          string         `yaml:"run"`
	Model        string         `yaml:"model"`
	Effort       string         `yaml:"effort"`
	Mounts       []string       `yaml:"mounts"`
	Allow        []string       `yaml:"allow"`
	Options      []string       `yaml:"options"`
	Timeout      time.Duration  `yaml:"timeout"`
	BudgetUSD    float64        `yaml:"budget_usd"`
	MaxTurns     int            `yaml:"max_turns"`
}

// OnFail is the one control-flow construct: when the step fails, re-run
// ResumeStep (an earlier agent step, by --resume) with the failure as its
// prompt, then try this step again, up to MaxAttempts attempts in total.
type OnFail struct {
	ResumeStep  string `yaml:"resume_step"`
	MaxAttempts int    `yaml:"max_attempts"`
}

// Parse decodes and validates a workflow file.
func Parse(ctx context.Context, data []byte) (*Workflow, error) {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)

	var w Workflow
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("decoding workflow: %w", err)
	}

	if err := w.Validate(ctx); err != nil {
		return nil, err
	}

	return &w, nil
}

// Validate checks the workflow's shape, the mount rules and the templates.
func (w *Workflow) Validate(ctx context.Context) error {
	if w.Name == "" {
		return ErrNoName
	}

	if len(w.Steps) == 0 {
		return ErrNoSteps
	}

	seen := make(map[string]int, len(w.Steps))

	for i := range w.Steps {
		st := &w.Steps[i]

		if st.Name == "" || seen[st.Name] > 0 {
			return fmt.Errorf("%w: step %d %q", ErrStepName, i, st.Name)
		}

		seen[st.Name] = i + 1

		if err := st.validate(ctx, w.Steps[:i]); err != nil {
			return fmt.Errorf("step %q: %w", st.Name, err)
		}
	}

	return nil
}

// Step returns the step named name, or nil.
func (w *Workflow) Step(name string) *Step {
	for i := range w.Steps {
		if w.Steps[i].Name == name {
			return &w.Steps[i]
		}
	}

	return nil
}

// Index returns the position of the step named name, or -1.
func (w *Workflow) Index(name string) int {
	for i := range w.Steps {
		if w.Steps[i].Name == name {
			return i
		}
	}

	return -1
}

// MountSets returns the step's mount sets, defaulting to repo and docs for
// agent steps and repo for command steps.
func (s *Step) MountSets(ctx context.Context) ([]typer.MountSet, error) {
	if len(s.Mounts) == 0 {
		if s.Kind == store.StepAgent {
			return []typer.MountSet{typer.MountRepo, typer.MountDocs}, nil
		}

		return []typer.MountSet{typer.MountRepo}, nil
	}

	sets := make([]typer.MountSet, 0, len(s.Mounts))

	for _, m := range s.Mounts {
		set, err := typer.ParseMountSet(ctx, m)
		if err != nil {
			return nil, fmt.Errorf("mounts: %w", err)
		}

		sets = append(sets, set)
	}

	return sets, nil
}

// Schema returns the step's output schema as JSON, or nil when it has none.
func (s *Step) Schema() (json.RawMessage, error) {
	if s.OutputSchema == nil {
		return nil, nil
	}

	data, err := json.Marshal(normalizeYAML(s.OutputSchema))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSchema, err)
	}

	return data, nil
}

// CommandTimeout is the step's timeout or the default.
func (s *Step) CommandTimeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}

	return DefaultCommandTimeout
}

func (s *Step) validate(ctx context.Context, earlier []Step) error {
	if err := s.validateKind(); err != nil {
		return err
	}

	if err := s.validateMounts(ctx); err != nil {
		return err
	}

	if err := s.validateOnFail(earlier); err != nil {
		return err
	}

	for name, src := range map[string]string{"prompt": s.Prompt, "run": s.Run} {
		if _, err := template.New(name).Funcs(templateFuncs()).Option("missingkey=error").Parse(src); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrTemplate, name, err)
		}
	}

	// Agent output rendered into shell source would be command injection
	// (a crafted line ends any heredoc); command steps get outputs as
	// environment variables instead.
	if stepsRef.MatchString(s.Run) {
		return ErrRunUsesSteps
	}

	if _, err := s.Schema(); err != nil {
		return err
	}

	return nil
}

func (s *Step) validateMounts(ctx context.Context) error {
	for _, m := range s.Mounts {
		set, err := typer.ParseMountSet(ctx, m)
		if err != nil {
			return fmt.Errorf("mounts: %w", err)
		}

		if set == typer.MountSSHKey && s.Kind != store.StepCommand {
			return ErrAgentSSHKey
		}
	}

	return nil
}

func (s *Step) validateOnFail(earlier []Step) error {
	if s.OnFail == nil {
		return nil
	}

	if s.OnFail.MaxAttempts < 1 {
		return ErrOnFailAttempts
	}

	for i := range earlier {
		if earlier[i].Name == s.OnFail.ResumeStep && earlier[i].Kind == store.StepAgent {
			return nil
		}
	}

	return fmt.Errorf("%w: %q", ErrOnFailTarget, s.OnFail.ResumeStep)
}

func (s *Step) validateKind() error {
	switch s.Kind {
	case store.StepAgent, store.StepAsk:
		if s.Prompt == "" {
			return ErrStepPrompt
		}

		return nil
	case store.StepCommand:
		if s.Run == "" {
			return ErrStepRun
		}

		return nil
	default:
		return fmt.Errorf("%w: %q", ErrStepKind, s.Kind)
	}
}

// normalizeYAML converts yaml.v3's map[string]any/[]any trees (which it
// already produces for string keys) recursively so json.Marshal accepts them
// even when a nested map came out keyed by any.
func normalizeYAML(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = normalizeYAML(val)
		}

		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[fmt.Sprint(k)] = normalizeYAML(val)
		}

		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = normalizeYAML(val)
		}

		return out
	default:
		return v
	}
}
