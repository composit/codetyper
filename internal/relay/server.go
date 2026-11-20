package relay

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
)

// Names the agent sees.
const (
	// ServerName is the MCP server name; tools appear as mcp__codetyper__<tool>.
	ServerName = "codetyper"
	// ToolAsk is the question tool.
	ToolAsk = "ask_user"
	// ToolPermission is the permission prompt tool.
	ToolPermission = "permission"
	// PermissionToolName is what --permission-prompt-tool takes.
	PermissionToolName = "mcp__" + ServerName + "__" + ToolPermission
	// Path is where the MCP endpoint is mounted.
	Path = "/mcp"
	// TokenEnv carries a run's bearer token into the agent's environment. The
	// MCP config references it as ${TokenEnv} so the token is never part of
	// a command line.
	TokenEnv = "CODETYPER_RELAY_TOKEN" //nolint:gosec // the variable's name, not a credential

	tokenBytes = 24
)

// Event kinds the relay reports through its Observer.
const (
	EventAsk        = "relay.ask"
	EventAnswer     = "relay.answer"
	EventPermission = "relay.permission"
	EventDecision   = "relay.decision"
)

// Errors.
var (
	ErrUnauthorized = errors.New("relay: unknown or missing bearer token")
	ErrNoRun        = errors.New("relay: no run on context")
	ErrNoAnswer     = errors.New("relay: handler returned no answer")
)

// Observer is told about every question and decision, for the event log.
type Observer func(ctx context.Context, runID, kind, payload string)

type runKey struct{}

// Server is the relay: one MCP server shared by every run, with a bearer
// token per run that maps requests back to it.
type Server struct {
	handler Handler
	observe Observer
	mcp     *mcp.Server
	tokens  map[string]string // token -> run id
	runs    map[string]string // run id -> token
	mu      sync.RWMutex
}

// New returns a Server that consults h for every question. observe may be nil.
func New(h Handler, observe Observer) *Server {
	s := &Server{
		handler: h,
		observe: observe,
		tokens:  make(map[string]string),
		runs:    make(map[string]string),
	}

	if s.observe == nil {
		s.observe = func(context.Context, string, string, string) {}
	}

	s.mcp = mcp.NewServer(&mcp.Implementation{Name: ServerName, Version: "v0.1.0"}, &mcp.ServerOptions{
		Instructions: "Tools the codetyper factory offers an unattended agent. Use ask_user when a decision is genuinely the operator's; the permission tool is called by Claude Code itself.",
	})

	s.registerTools()

	return s
}

// Register mints a bearer token for runID, replacing any previous one.
func (s *Server) Register(_ context.Context, runID string) (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating token: %w", err)
	}

	token := hex.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()

	if old, ok := s.runs[runID]; ok {
		delete(s.tokens, old)
	}

	s.tokens[token] = runID
	s.runs[runID] = token

	return token, nil
}

// Unregister revokes runID's token.
func (s *Server) Unregister(_ context.Context, runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if token, ok := s.runs[runID]; ok {
		delete(s.tokens, token)
		delete(s.runs, runID)
	}
}

// Handler serves the MCP endpoint at Path behind bearer authentication.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(Path, s.auth(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcp }, nil)))

	return mux
}

// Config describes this relay to an agent: the server entry for
// --mcp-config. The bearer header references TokenEnv, which Attach sets.
func Config(baseURL string) agent.MCPServer {
	return agent.MCPServer{
		Name:    ServerName,
		URL:     strings.TrimSuffix(baseURL, "/") + Path,
		Headers: map[string]string{"Authorization": "Bearer ${" + TokenEnv + "}"},
	}
}

// Attach points spec at this relay for a run: the MCP server, the permission
// prompt tool, and the run's token in the environment.
func Attach(spec *agent.Spec, baseURL, token string) {
	spec.MCP = []agent.MCPServer{Config(baseURL)}
	spec.PermissionTool = PermissionToolName

	if spec.Env == nil {
		spec.Env = make(map[string]string, 1)
	}

	spec.Env[TokenEnv] = token
}

// RunFromContext returns the run id the auth middleware attached.
func RunFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(runKey{}).(string)

	return id, ok
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			unauthorized(w)

			return
		}

		s.mu.RLock()
		runID, found := s.tokens[token]
		s.mu.RUnlock()

		if !found {
			unauthorized(w)

			return
		}

		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), runKey{}, runID)))
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="codetyper"`)
	http.Error(w, ErrUnauthorized.Error(), http.StatusUnauthorized)
}

func (s *Server) registerTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name: ToolAsk,
		Description: "Ask the human operator a question and wait for the answer. Use it only when a decision is " +
			"genuinely theirs: ambiguous or conflicting requirements, an irreversible action, a trade-off the task " +
			"does not settle. It may take a while. If the response says the answer is deferred, summarize your state " +
			"in your final message and stop; you will be resumed with the answer.",
	}, s.ask)

	s.mcp.AddTool(&mcp.Tool{
		Name:        ToolPermission,
		Description: "Permission prompt handler used by Claude Code; not for direct use.",
		InputSchema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"tool_name":   {Type: "string"},
				"input":       {Type: "object"},
				"tool_use_id": {Type: "string"},
			},
		},
	}, s.permission)
}

func (s *Server) ask(ctx context.Context, _ *mcp.CallToolRequest, req AskRequest) (*mcp.CallToolResult, AskResponse, error) {
	runID, ok := RunFromContext(ctx)
	if !ok {
		return nil, AskResponse{}, ErrNoRun
	}

	s.observe(ctx, runID, EventAsk, mustJSON(req))

	resp, err := s.handler.Ask(ctx, runID, &req)
	if err != nil {
		return nil, AskResponse{}, fmt.Errorf("asking operator: %w", err)
	}

	if resp == nil {
		return nil, AskResponse{}, ErrNoAnswer
	}

	text := resp.Answer
	if resp.Deferred {
		text = DeferredAnswer
	}

	s.observe(ctx, runID, EventAnswer, mustJSON(resp))

	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, *resp, nil
}

func (s *Server) permission(ctx context.Context, call *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	runID, ok := RunFromContext(ctx)
	if !ok {
		return nil, ErrNoRun
	}

	raw := call.Params.Arguments
	s.observe(ctx, runID, EventPermission, string(raw))

	req := PermissionRequest{Raw: raw}
	if err := json.Unmarshal(raw, &req); err != nil {
		slog.WarnContext(ctx, "permission request is not the expected shape", "error", err, "raw", string(raw))
	}

	decision, err := s.handler.Permission(ctx, runID, &req)
	if err != nil {
		return nil, fmt.Errorf("deciding permission: %w", err)
	}

	text := mustJSON(decision)
	s.observe(ctx, runID, EventDecision, text)

	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
}

func mustJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error())
	}

	return string(data)
}
