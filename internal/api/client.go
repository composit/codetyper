package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
)

const (
	clientTimeout = 10 * time.Second
	healthTimeout = time.Second
	maxErrBody    = 4096
)

// Client talks to a running daemon.
type Client struct {
	HTTP    *http.Client
	BaseURL string
	Token   string
}

// Up reports whether the daemon answers /healthz.
func (c *Client) Up(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/healthz", http.NoBody)
	if err != nil {
		return false
	}

	resp, err := c.http().Do(req)
	if err != nil || resp == nil {
		return false
	}

	_ = resp.Body.Close() //nolint:errcheck // liveness probe

	return resp.StatusCode == http.StatusOK
}

// CreateRun submits a task.
func (c *Client) CreateRun(ctx context.Context, t *task.Task) (*store.Run, error) {
	body, err := json.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("encoding task: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/runs", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := c.http().Do(req)
	if err != nil || resp == nil {
		return nil, fmt.Errorf("submitting run: %w", err)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // response fully read below
	}()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("%w: daemon answered %s: %s", ErrBadRequest, resp.Status, strings.TrimSpace(string(data[:min(len(data), maxErrBody)])))
	}

	var run store.Run
	if err := json.Unmarshal(data, &run); err != nil {
		return nil, fmt.Errorf("decoding run: %w", err)
	}

	return &run, nil
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}

	return &http.Client{Timeout: clientTimeout}
}
