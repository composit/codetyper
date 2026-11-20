package workflow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"git.sr.ht/~mr_mattr/codetyper/workflows"
)

// ErrUnknownWorkflow is returned when neither the directory nor the embedded
// set has a workflow of that name.
var ErrUnknownWorkflow = errors.New("workflow: unknown workflow")

var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Loader finds workflow definitions by name: <Dir>/<name>.yaml first, then
// the embedded defaults.
type Loader struct {
	Dir string
}

// Source is a workflow definition and where it came from.
type Source struct {
	Origin string
	YAML   []byte
}

// Find returns the YAML of the named workflow and where it came from.
func (l *Loader) Find(_ context.Context, name string) (*Source, error) {
	if !namePattern.MatchString(name) {
		return nil, fmt.Errorf("%w: %q", ErrUnknownWorkflow, name)
	}

	if l.Dir != "" {
		path := filepath.Join(l.Dir, name+".yaml")

		data, err := os.ReadFile(filepath.Clean(path))
		if err == nil {
			return &Source{Origin: path, YAML: data}, nil
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
	}

	data, err := workflows.FS.ReadFile(name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownWorkflow, name)
	}

	return &Source{Origin: "embedded:" + name, YAML: data}, nil
}

// Load finds and parses the named workflow.
func (l *Loader) Load(ctx context.Context, name string) (*Workflow, []byte, error) {
	src, err := l.Find(ctx, name)
	if err != nil {
		return nil, nil, err
	}

	w, err := Parse(ctx, src.YAML)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", src.Origin, err)
	}

	return w, src.YAML, nil
}
