package notify_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/notify"
)

type capture struct {
	header http.Header
	path   string
	body   string
	mu     sync.Mutex
	status int
}

func (c *capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()

	body, _ := io.ReadAll(r.Body) //nolint:errcheck // test server
	c.path = r.URL.Path
	c.body = string(body)
	c.header = r.Header.Clone()

	w.WriteHeader(c.status)
}

func TestNtfyNotify(t *testing.T) {
	t.Parallel()

	srv := &capture{status: http.StatusOK}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	n := &notify.Ntfy{URL: ts.URL + "/", Topic: "codetyper-abc", Token: "tk_secret"}

	err := n.Notify(t.Context(), &inbox.Notification{Title: "codetyper: Export", Body: "needs an answer", ClickURL: "http://factory-host:7777/inbox", Tags: []string{"question", "ask"}})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}

	if srv.path != "/codetyper-abc" || srv.body != "needs an answer" {
		t.Errorf("request = %s %q", srv.path, srv.body)
	}

	h := srv.header
	if h.Get("Title") != "codetyper: Export" || h.Get("Click") != "http://factory-host:7777/inbox" || h.Get("Tags") != "question,ask" || h.Get("Authorization") != "Bearer tk_secret" {
		t.Errorf("headers = %v", h)
	}
}

func TestNtfyRejected(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(&capture{status: http.StatusForbidden})
	t.Cleanup(ts.Close)

	n := &notify.Ntfy{URL: ts.URL, Topic: "t"}
	if err := n.Notify(t.Context(), &inbox.Notification{Title: "x"}); !errors.Is(err, notify.ErrNtfy) {
		t.Errorf("Notify = %v, want ErrNtfy", err)
	}
}

func TestNtfyDisabledWithoutTopic(t *testing.T) {
	t.Parallel()

	n := &notify.Ntfy{URL: "http://127.0.0.1:1"}
	if err := n.Notify(t.Context(), &inbox.Notification{Title: "x"}); err != nil {
		t.Errorf("Notify without topic = %v, want nil", err)
	}
}
