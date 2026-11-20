// Package notify delivers the factory's notifications to the operator over
// ntfy (https://ntfy.sh or a self-hosted server).
package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
)

const (
	defaultTimeout = 10 * time.Second
	maxErrorBody   = 512
)

// ErrNtfy is returned when the ntfy server rejects a message.
var ErrNtfy = errors.New("ntfy: server rejected the message")

// Ntfy posts to one topic.
type Ntfy struct {
	// Client is optional; a 10 s client is used when nil.
	Client *http.Client
	// URL is the server, e.g. https://ntfy.sh.
	URL string
	// Topic is the (unguessable) topic name.
	Topic string
	// Token is an optional access token.
	Token string
}

// Notify publishes n. The body is the message; title, click URL and tags go
// in headers as ntfy expects.
func (n *Ntfy) Notify(ctx context.Context, msg *inbox.Notification) error {
	if n.Topic == "" {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(n.URL, "/")+"/"+n.Topic, strings.NewReader(msg.Body))
	if err != nil {
		return fmt.Errorf("building ntfy request: %w", err)
	}

	req.Header.Set("Title", msg.Title)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")

	if msg.ClickURL != "" {
		req.Header.Set("Click", msg.ClickURL)
	}

	if len(msg.Tags) > 0 {
		req.Header.Set("Tags", strings.Join(msg.Tags, ","))
	}

	if n.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.Token)
	}

	client := n.Client
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout}
	}

	resp, err := client.Do(req)
	if err != nil || resp == nil {
		return fmt.Errorf("posting to ntfy: %w", err)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // nothing useful to do with a close error after reading
	}()

	if resp.StatusCode >= http.StatusBadRequest {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody)) //nolint:errcheck // best-effort detail for the error

		return fmt.Errorf("%w: %s: %s", ErrNtfy, resp.Status, strings.TrimSpace(string(body)))
	}

	return nil
}
