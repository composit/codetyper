package config

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const (
	// TokenFile is where the generated API token lives, under the state dir.
	TokenFile = "api.token"

	tokenBytes = 32
	dirPerm    = 0o700
	filePerm   = 0o600
)

// EnsureAPIToken fills c.API.Token when the configuration left it empty:
// from <state_dir>/api.token, generating and saving a random token on first
// use. The daemon and the CLI on the same host therefore always share a
// secret without anyone having to write one down.
func (c *Config) EnsureAPIToken(ctx context.Context) error {
	if c.API.Token != "" {
		return nil
	}

	path := filepath.Join(c.StateDir, TokenFile)

	data, err := os.ReadFile(filepath.Clean(path))
	if err == nil && strings.TrimSpace(string(data)) != "" {
		c.API.Token = strings.TrimSpace(string(data))

		return nil
	}

	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("reading %s: %w", path, err)
	}

	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Errorf("generating api token: %w", err)
	}

	token := hex.EncodeToString(buf)

	if err := os.MkdirAll(c.StateDir, dirPerm); err != nil {
		return fmt.Errorf("creating %s: %w", c.StateDir, err)
	}

	if err := os.WriteFile(path, []byte(token+"\n"), filePerm); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}

	slog.InfoContext(ctx, "generated api token", "path", path)

	c.API.Token = token

	return nil
}
