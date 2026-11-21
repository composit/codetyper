package claudecode_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
)

const resultJSON = `{"type":"result","subtype":"success","is_error":false,"duration_ms":4321,"duration_api_ms":4000,` +
	`"num_turns":3,"result":"pong","session_id":"S1","total_cost_usd":0.0123,"stop_reason":"end_turn","terminal_reason":"completed",` +
	`"usage":{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":100,"cache_creation_input_tokens":50},` +
	`"modelUsage":{"claude-haiku-4-5":{"inputTokens":5,"outputTokens":2,"cacheReadInputTokens":100,"cacheCreationInputTokens":50,"costUSD":0.0123}},` +
	`"permission_denials":[{"tool_name":"Bash","tool_use_id":"t1","tool_input":{"command":"rm -rf /"}}],` +
	`"structured_output":{"summary":"ok"}}`

func TestClassify(t *testing.T) {
	t.Parallel()

	if k := claudecode.Classify(t.Context(), []byte(`{"type":"system","subtype":"init"}`)); k.Type != "system" || k.Subtype != "init" {
		t.Errorf("Classify = %+v", k)
	}

	if k := claudecode.Classify(t.Context(), []byte("not json")); k != (claudecode.Kind{}) {
		t.Errorf("Classify(not json) = %+v", k)
	}
}

func TestParseResult(t *testing.T) {
	t.Parallel()

	turn, err := claudecode.ParseResult(t.Context(), []byte(resultJSON))
	if err != nil {
		t.Fatalf("ParseResult: %v", err)
	}

	want := &agent.Turn{
		SessionID:        "S1",
		Subtype:          "success",
		StopReason:       "end_turn",
		TerminalReason:   "completed",
		ResultText:       "pong",
		StructuredOutput: json.RawMessage(`{"summary":"ok"}`),
		Raw:              json.RawMessage(resultJSON),
		CostUSD:          0.0123,
		DurationMS:       4321,
		DurationAPIMS:    4000,
		NumTurns:         3,
		Usage:            agent.Usage{InputTokens: 5, OutputTokens: 2, CacheReadTokens: 100, CacheWriteTokens: 50},
		ModelUsage: map[string]agent.ModelUsage{
			"claude-haiku-4-5": {InputTokens: 5, OutputTokens: 2, CacheReadTokens: 100, CacheWriteTokens: 50, CostUSD: 0.0123},
		},
		Denials: []agent.PermissionDenial{{ToolName: "Bash", ToolUseID: "t1", ToolInput: json.RawMessage(`{"command":"rm -rf /"}`)}},
	}

	if !reflect.DeepEqual(turn, want) {
		t.Errorf("ParseResult =\n%+v\nwant\n%+v", turn, want)
	}

	if !turn.Succeeded() {
		t.Error("Succeeded() = false for a success result")
	}
}

func TestUnconnectedServers(t *testing.T) {
	t.Parallel()

	line := `{"type":"system","subtype":"init","mcp_servers":[{"name":"codetyper","status":"failed"},{"name":"ok","status":"connected"}],"mcp_server_errors":[{"name":"skipped","error":"no type"}]}`

	got := claudecode.UnconnectedServers(t.Context(), []byte(line))
	if len(got) != 2 || got[0] != "codetyper: failed" || got[1] != "skipped: no type" {
		t.Errorf("UnconnectedServers = %v", got)
	}

	if got := claudecode.UnconnectedServers(t.Context(), []byte(`{"type":"system","subtype":"init","mcp_servers":[{"name":"codetyper","status":"connected"}]}`)); got != nil {
		t.Errorf("all connected = %v, want nil", got)
	}
}

func TestParseResultError(t *testing.T) {
	t.Parallel()

	line := `{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["Reached max turns (3)"],"num_turns":3,"total_cost_usd":0.5,"session_id":"S2"}`

	turn, err := claudecode.ParseResult(t.Context(), []byte(line))
	if err != nil {
		t.Fatalf("ParseResult: %v", err)
	}

	if turn.Succeeded() || turn.Subtype != "error_max_turns" || turn.ResultText != "Reached max turns (3)" {
		t.Errorf("turn = %+v", turn)
	}

	if _, err := claudecode.ParseResult(t.Context(), []byte("{")); err == nil {
		t.Error("ParseResult(bad json): want error")
	}
}
