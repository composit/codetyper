package relay_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
)

type bearer struct {
	next  http.RoundTripper
	token string
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)

	return b.next.RoundTrip(r) //nolint:wrapcheck // transport passthrough
}

type recorder struct {
	events []string
	mu     sync.Mutex
}

func (r *recorder) observe(_ context.Context, runID, kind, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.events = append(r.events, runID+":"+kind)
}

func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.events...)
}

func connect(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   url + relay.Path,
		HTTPClient: &http.Client{Transport: bearer{token: token, next: http.DefaultTransport}},
	}

	session, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Logf("Close: %v", err)
		}
	})

	return session
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()

	if len(res.Content) == 0 {
		t.Fatalf("no content in %+v", res)
	}

	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] is %T, want text", res.Content[0])
	}

	return tc.Text
}

func TestAskUserRoundTrip(t *testing.T) {
	t.Parallel()

	h := &relay.Scripted{AskAnswer: "blue", AskDelay: 50 * time.Millisecond}
	rec := &recorder{}
	srv := relay.New(h, rec.observe)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	token, err := srv.Register(t.Context(), "run-1")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	session := connect(t, ts.URL, token)

	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      relay.ToolAsk,
		Arguments: map[string]any{"question": "which color?", "options": []string{"red", "blue"}},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	if got := textOf(t, res); got != "blue" {
		t.Errorf("ask_user text = %q, want blue", got)
	}

	asks := h.Asks()
	if len(asks) != 1 || asks[0].Question != "which color?" || len(asks[0].Options) != 2 {
		t.Errorf("recorded asks = %+v", asks)
	}

	if got := rec.all(); len(got) != 2 || got[0] != "run-1:relay.ask" || got[1] != "run-1:relay.answer" {
		t.Errorf("observed = %v", got)
	}
}

func permissionSession(t *testing.T, h *relay.Scripted) *mcp.ClientSession {
	t.Helper()

	srv := relay.New(h, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	token, err := srv.Register(t.Context(), "run-2")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	return connect(t, ts.URL, token)
}

func decide(t *testing.T, session *mcp.ClientSession) relay.PermissionDecision {
	t.Helper()

	args := map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "ls"}, "tool_use_id": "tu1", "extra": true}

	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: relay.ToolPermission, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	var decision relay.PermissionDecision
	if err := json.Unmarshal([]byte(textOf(t, res)), &decision); err != nil {
		t.Fatalf("decision not json: %v", err)
	}

	return decision
}

func TestPermissionAllow(t *testing.T) {
	t.Parallel()

	h := &relay.Scripted{Allow: true}
	session := permissionSession(t, h)

	decision := decide(t, session)
	if decision.Behavior != relay.BehaviorAllow || string(decision.UpdatedInput) != `{"command":"ls"}` {
		t.Errorf("decision = %+v", decision)
	}

	perms := h.Permissions()
	if len(perms) != 1 || perms[0].ToolName != "Bash" || perms[0].ToolUseID != "tu1" || !strings.Contains(string(perms[0].Raw), `"extra":true`) {
		t.Errorf("recorded permissions = %+v", perms)
	}
}

func TestPermissionDeny(t *testing.T) {
	t.Parallel()

	h := &relay.Scripted{DenyMessage: "not in this factory"}
	session := permissionSession(t, h)

	decision := decide(t, session)
	if decision.Behavior != relay.BehaviorDeny || decision.Message != "not in this factory" {
		t.Errorf("deny decision = %+v", decision)
	}
}

func TestAuth(t *testing.T) {
	t.Parallel()

	srv := relay.New(&relay.Scripted{}, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	token, err := srv.Register(t.Context(), "run-3")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	for name, tok := range map[string]string{"missing": "", "wrong": "nope"} {
		if status := post(t, ts.URL+relay.Path, tok); status != http.StatusUnauthorized {
			t.Errorf("%s token: status %d, want 401", name, status)
		}
	}

	srv.Unregister(t.Context(), "run-3")

	if status := post(t, ts.URL+relay.Path, token); status != http.StatusUnauthorized {
		t.Errorf("revoked token: status %d, want 401", status)
	}
}

// post sends an empty JSON body with the given bearer token (none if empty)
// and returns the status code.
func post(t *testing.T, url, token string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp == nil {
		t.Fatalf("Do: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Logf("closing body: %v", err)
	}

	return resp.StatusCode
}

func TestConfig(t *testing.T) {
	t.Parallel()

	spec := &agent.Spec{}
	relay.Attach(spec, "http://127.0.0.1:7777/", "tok")

	if len(spec.MCP) != 1 || spec.MCP[0].Name != "codetyper" || spec.MCP[0].URL != "http://127.0.0.1:7777/mcp" {
		t.Errorf("MCP = %+v", spec.MCP)
	}

	if spec.MCP[0].Headers["Authorization"] != "Bearer ${CODETYPER_RELAY_TOKEN}" {
		t.Errorf("header must reference the environment, got %q", spec.MCP[0].Headers["Authorization"])
	}

	if spec.Env[relay.TokenEnv] != "tok" || spec.PermissionTool != relay.PermissionToolName {
		t.Errorf("spec = %+v", spec)
	}

	if relay.PermissionToolName != "mcp__codetyper__permission" {
		t.Errorf("PermissionToolName = %q", relay.PermissionToolName)
	}
}
