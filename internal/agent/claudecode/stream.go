package claudecode

import (
	"context"
	"encoding/json"
	"fmt"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
)

// Message types on the stream-json protocol.
const (
	TypeSystem    = "system"
	TypeAssistant = "assistant"
	TypeUser      = "user"
	TypeResult    = "result"
)

// envelope is the part of every stream-json line the driver looks at.
type envelope struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
}

// resultLine is the final message of a turn.
type resultLine struct {
	ModelUsage       map[string]modelUsage `json:"modelUsage"`
	Subtype          string                `json:"subtype"`
	SessionID        string                `json:"session_id"`
	Result           string                `json:"result"`
	StopReason       string                `json:"stop_reason"`
	TerminalReason   string                `json:"terminal_reason"`
	StructuredOutput json.RawMessage       `json:"structured_output"`
	Denials          []denial              `json:"permission_denials"`
	Errors           []string              `json:"errors"`
	Usage            usage                 `json:"usage"`
	TotalCostUSD     float64               `json:"total_cost_usd"`
	DurationMS       int64                 `json:"duration_ms"`
	DurationAPIMS    int64                 `json:"duration_api_ms"`
	NumTurns         int                   `json:"num_turns"`
	IsError          bool                  `json:"is_error"`
}

type usage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

type modelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
}

type denial struct {
	ToolName  string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id"`
	ToolInput json.RawMessage `json:"tool_input"`
}

// Kind is the type and subtype of one protocol line.
type Kind struct {
	Type    string
	Subtype string
}

// Classify returns the kind of one protocol line. Lines that are not JSON
// objects classify as the zero Kind so callers can store them and move on.
func Classify(_ context.Context, line []byte) Kind {
	var env envelope
	if err := json.Unmarshal(line, &env); err != nil {
		return Kind{}
	}

	return Kind{Type: env.Type, Subtype: env.Subtype}
}

// initLine is the system/init message's MCP server list.
type initLine struct {
	MCPServers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`
	MCPServerErrors []struct {
		Name  string `json:"name"`
		Error string `json:"error"`
	} `json:"mcp_server_errors"`
}

// UnconnectedServers returns the MCP servers the init line reports as not
// connected, with any error text, so a missing relay is visible at once
// instead of as a failed first tool call.
func UnconnectedServers(_ context.Context, line []byte) []string {
	var in initLine
	if err := json.Unmarshal(line, &in); err != nil {
		return nil
	}

	var out []string

	for _, s := range in.MCPServers {
		if s.Status != "connected" {
			out = append(out, s.Name+": "+s.Status)
		}
	}

	for _, e := range in.MCPServerErrors {
		out = append(out, e.Name+": "+e.Error)
	}

	return out
}

// ParseResult decodes a result line into a Turn.
func ParseResult(_ context.Context, line []byte) (*agent.Turn, error) {
	var r resultLine
	if err := json.Unmarshal(line, &r); err != nil {
		return nil, fmt.Errorf("decoding result line: %w", err)
	}

	turn := &agent.Turn{
		SessionID:        r.SessionID,
		Subtype:          r.Subtype,
		StopReason:       r.StopReason,
		TerminalReason:   r.TerminalReason,
		ResultText:       r.Result,
		StructuredOutput: r.StructuredOutput,
		Raw:              json.RawMessage(append([]byte(nil), line...)),
		CostUSD:          r.TotalCostUSD,
		DurationMS:       r.DurationMS,
		DurationAPIMS:    r.DurationAPIMS,
		NumTurns:         r.NumTurns,
		IsError:          r.IsError,
		Usage: agent.Usage{
			InputTokens:      r.Usage.InputTokens,
			OutputTokens:     r.Usage.OutputTokens,
			CacheReadTokens:  r.Usage.CacheReadInputTokens,
			CacheWriteTokens: r.Usage.CacheCreationInputTokens,
		},
	}

	if r.IsError && turn.ResultText == "" && len(r.Errors) > 0 {
		turn.ResultText = r.Errors[0]
	}

	if len(r.ModelUsage) > 0 {
		turn.ModelUsage = make(map[string]agent.ModelUsage, len(r.ModelUsage))
		for model, mu := range r.ModelUsage {
			turn.ModelUsage[model] = agent.ModelUsage{
				InputTokens:      mu.InputTokens,
				OutputTokens:     mu.OutputTokens,
				CacheReadTokens:  mu.CacheReadInputTokens,
				CacheWriteTokens: mu.CacheCreationInputTokens,
				CostUSD:          mu.CostUSD,
			}
		}
	}

	for _, d := range r.Denials {
		turn.Denials = append(turn.Denials, agent.PermissionDenial{ToolName: d.ToolName, ToolUseID: d.ToolUseID, ToolInput: d.ToolInput})
	}

	return turn, nil
}
