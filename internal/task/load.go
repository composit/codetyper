package task

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Load reads and parses a task file.
func Load(ctx context.Context, path string) (*Task, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("reading task file: %w", err)
	}

	t, err := Parse(ctx, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	return t, nil
}
