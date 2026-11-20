package typer

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
)

// ErrImageMissing is returned when a project's dev image is not built.
var ErrImageMissing = errors.New("typer: container image not found")

// DevImage is the name of a project's dev image, built by `just build` in
// ~/repos/<repo> from the shared Dockerfile.
func DevImage(repoName string) string {
	return "localhost/" + repoName + "-dev:latest"
}

// CheckImage fails fast, with the fix in the message, when image is absent.
func CheckImage(ctx context.Context, image, repoName string) error {
	cmd := exec.CommandContext(ctx, podmanBinary, "image", "exists", image) //nolint:gosec // the image name is ours
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s (build it with `just build` in ~/repos/%s): %w", ErrImageMissing, image, repoName, err)
	}

	return nil
}
