// Package task defines the contract every trigger hands to the factory: which
// workflow to run, against which repo, and what the work is. The CLI reads it
// from a YAML file and the HTTP API from a request body; both go through
// Parse so the validation is the same.
package task

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// DefaultBase is the branch a run forks from when the task does not say.
	DefaultBase = "main"
	// BranchPrefix prefixes every factory-created branch.
	BranchPrefix = "factory/"

	shortIDLen = 8
	maxSlugLen = 40
)

// Validation errors. Callers match them with errors.Is.
var (
	ErrMissingWorkflow = errors.New("task: workflow is required")
	ErrMissingRepo     = errors.New("task: repo is required")
	ErrMissingTitle    = errors.New("task: title is required")
	ErrBadRepo         = errors.New("task: repo must be a plain directory name")
	ErrBadBranch       = errors.New("task: branch is not a valid ref name")
	ErrBadReference    = errors.New("task: reference must be a relative path inside the repo")
	ErrNegativeLimit   = errors.New("task: limits must not be negative")
)

var (
	repoNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	refNamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	slugPattern     = regexp.MustCompile(`[^a-z0-9]+`)
)

// Task is the payload a trigger hands in.
type Task struct {
	Workflow   string   `json:"workflow"             yaml:"workflow"`
	Repo       string   `json:"repo"                 yaml:"repo"`
	Base       string   `json:"base"                 yaml:"base"`
	Branch     string   `json:"branch,omitempty"     yaml:"branch,omitempty"`
	Title      string   `json:"title"                yaml:"title"`
	Body       string   `json:"body"                 yaml:"body"`
	Levers     Levers   `json:"levers"               yaml:"levers,omitempty"`
	References []string `json:"references,omitempty" yaml:"references,omitempty"`
	Limits     Limits   `json:"limits"               yaml:"limits,omitempty"`
}

// Limits caps what one run may spend. Zero means "use the factory default".
type Limits struct {
	BudgetUSD float64 `json:"budget_usd,omitempty" yaml:"budget_usd,omitempty"`
	MaxTurns  int     `json:"max_turns,omitempty"  yaml:"max_turns,omitempty"`
}

// Levers are the per-task overrides of the knobs the factory will later tune.
// Empty means "inherit from the workflow or factory default".
type Levers struct {
	Model  string `json:"model,omitempty"  yaml:"model,omitempty"`
	Effort string `json:"effort,omitempty" yaml:"effort,omitempty"`
}

// Parse decodes a task from YAML (or JSON, which YAML accepts) and validates
// it. Unknown fields are an error so typos in task files are caught.
func Parse(ctx context.Context, data []byte) (*Task, error) {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)

	var t Task
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("decoding task: %w", err)
	}

	if err := t.Validate(ctx); err != nil {
		return nil, err
	}

	return &t, nil
}

// Validate checks the required fields and the shape of the optional ones. It
// does not apply defaults; see ApplyDefaults.
func (t *Task) Validate(_ context.Context) error {
	if err := t.validateNames(); err != nil {
		return err
	}

	for _, ref := range t.References {
		if !validReference(ref) {
			return fmt.Errorf("%w: %q", ErrBadReference, ref)
		}
	}

	if t.Limits.BudgetUSD < 0 || t.Limits.MaxTurns < 0 {
		return ErrNegativeLimit
	}

	return nil
}

// ApplyDefaults fills Base and Branch when the trigger left them empty. The
// branch is factory/<slug>-<short run id> so two runs of the same task never
// collide.
func (t *Task) ApplyDefaults(_ context.Context, runID string) {
	if t.Base == "" {
		t.Base = DefaultBase
	}

	if t.Branch == "" {
		short := runID
		if len(short) > shortIDLen {
			short = short[:shortIDLen]
		}

		t.Branch = BranchPrefix + Slug(t.Title) + "-" + short
	}
}

func (t *Task) validateNames() error {
	if t.Workflow == "" {
		return ErrMissingWorkflow
	}

	if err := t.validateRepo(); err != nil {
		return err
	}

	if t.Title == "" {
		return ErrMissingTitle
	}

	if t.Branch != "" && !validRefName(t.Branch) {
		return fmt.Errorf("%w: %q", ErrBadBranch, t.Branch)
	}

	if t.Base != "" && !validRefName(t.Base) {
		return fmt.Errorf("%w: base %q", ErrBadBranch, t.Base)
	}

	return nil
}

func (t *Task) validateRepo() error {
	if t.Repo == "" {
		return ErrMissingRepo
	}

	if !repoNamePattern.MatchString(t.Repo) || t.Repo == "." || t.Repo == ".." {
		return fmt.Errorf("%w: %q", ErrBadRepo, t.Repo)
	}

	return nil
}

// Slug turns a title into a lowercase, dash-separated branch fragment of at
// most maxSlugLen characters; an empty result becomes "task".
func Slug(title string) string {
	s := slugPattern.ReplaceAllString(strings.ToLower(title), "-")
	s = strings.Trim(s, "-")

	if len(s) > maxSlugLen {
		s = strings.Trim(s[:maxSlugLen], "-")
	}

	if s == "" {
		return "task"
	}

	return s
}

func validRefName(name string) bool {
	if !refNamePattern.MatchString(name) {
		return false
	}

	return !strings.Contains(name, "..") && !strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".lock")
}

func validReference(ref string) bool {
	if ref == "" || filepath.IsAbs(ref) {
		return false
	}

	clean := filepath.Clean(ref)
	if clean == "." || strings.HasPrefix(clean, "..") {
		return false
	}

	return true
}
