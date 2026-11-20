// Package relay is the factory's side of the conversation with a running
// agent: an MCP server the agent reaches over loopback that offers ask_user
// (a question for the operator) and permission (Claude Code's permission
// prompt tool). Each run authenticates with its own bearer token. What the
// tools do with a question is up to the Handler; the runner's handler
// records it, notifies, and waits, while Scripted answers from a script for
// tests and protocol experiments.
package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// Permission behaviors Claude Code understands.
const (
	BehaviorAllow = "allow"
	BehaviorDeny  = "deny"
)

// DeferredAnswer is what the agent reads when nobody answered in time.
const DeferredAnswer = "No answer arrived within the wait window; the operator will answer later. " +
	"Do not guess. In your final message summarize what you have done, what you were about to do, " +
	"and the decision you need, then stop. You will be resumed with the answer."

// Handler decides what the relay tells the agent.
type Handler interface {
	// Ask relays a question to the operator and blocks until an answer
	// arrives or the wait window ends (Deferred).
	Ask(ctx context.Context, runID string, req *AskRequest) (*AskResponse, error)
	// Permission decides a tool call Claude Code could not resolve from its
	// own rules.
	Permission(ctx context.Context, runID string, req *PermissionRequest) (*PermissionDecision, error)
}

// AskRequest is the ask_user tool's input.
type AskRequest struct {
	Question string   `json:"question" jsonschema:"the question, phrased so a short answer settles it"`
	Context  string   `json:"context,omitempty" jsonschema:"what you were doing and why the answer matters"`
	Options  []string `json:"options,omitempty" jsonschema:"short answers the operator can pick from, if any"`
}

// AskResponse is the ask_user tool's output.
type AskResponse struct {
	Answer   string `json:"answer"`
	Deferred bool   `json:"deferred,omitempty"`
}

// PermissionRequest is what Claude Code sends to the permission prompt tool.
// Raw keeps the whole argument object for the record.
type PermissionRequest struct {
	ToolName  string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

// PermissionDecision is the prompt tool's answer, returned to Claude Code as
// JSON text.
type PermissionDecision struct {
	Behavior     string          `json:"behavior"`
	Message      string          `json:"message,omitempty"`
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
}

// Allow returns an allow decision that passes the input through unchanged.
func Allow(req *PermissionRequest) *PermissionDecision {
	return &PermissionDecision{Behavior: BehaviorAllow, UpdatedInput: req.Input}
}

// Deny returns a deny decision with a message the agent will read.
func Deny(message string) *PermissionDecision {
	return &PermissionDecision{Behavior: BehaviorDeny, Message: message}
}

// Scripted is a Handler for tests and experiments: it records every request,
// answers questions after a delay, and denies every permission unless Allow
// is set. Denying is the default so a probe pointed at a real repository
// cannot approve anything by accident.
type Scripted struct {
	AskAnswer   string
	DenyMessage string
	asks        []AskRequest
	permissions []PermissionRequest
	AskDelay    time.Duration
	mu          sync.Mutex
	Allow       bool
}

// Ask records the question, waits AskDelay (or until ctx ends) and answers.
func (s *Scripted) Ask(ctx context.Context, _ string, req *AskRequest) (*AskResponse, error) {
	s.mu.Lock()
	s.asks = append(s.asks, *req)
	s.mu.Unlock()

	if s.AskDelay > 0 {
		timer := time.NewTimer(s.AskDelay)
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting to answer: %w", ctx.Err())
		}
	}

	return &AskResponse{Answer: s.AskAnswer}, nil
}

// Permission records the request and allows it only when Allow is set.
func (s *Scripted) Permission(_ context.Context, _ string, req *PermissionRequest) (*PermissionDecision, error) {
	s.mu.Lock()
	s.permissions = append(s.permissions, *req)
	s.mu.Unlock()

	if s.Allow {
		return Allow(req), nil
	}

	message := s.DenyMessage
	if message == "" {
		message = "the scripted operator denies everything it was not told to allow"
	}

	return Deny(message), nil
}

// Asks returns the recorded questions.
func (s *Scripted) Asks() []AskRequest {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]AskRequest(nil), s.asks...)
}

// Permissions returns the recorded permission requests.
func (s *Scripted) Permissions() []PermissionRequest {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]PermissionRequest(nil), s.permissions...)
}
