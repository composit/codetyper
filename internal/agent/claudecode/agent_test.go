package claudecode_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/agent"
	"git.sr.ht/~mr_mattr/codetyper/internal/agent/claudecode"
)

// fakeClaude writes a shell script that behaves like `claude -p` for the
// test: it records its argv and stdin, emits canned protocol lines and exits
// with $EXIT_CODE. With $HANG set it waits for SIGINT before printing the
// result, which is how Claude Code behaves when interrupted.
type fake struct {
	binary, argvFile, stdinFile string
}

func fakeClaude(t *testing.T) fake {
	t.Helper()

	dir := t.TempDir()
	f := fake{
		binary:    filepath.Join(dir, "claude"),
		argvFile:  filepath.Join(dir, "argv"),
		stdinFile: filepath.Join(dir, "stdin"),
	}

	script := `#!/usr/bin/env bash
printf '%s\n' "$@" > "$ARGV_FILE"
if [ ! -t 0 ]; then cat > "$STDIN_FILE"; fi
echo '{"type":"system","subtype":"init","session_id":"S"}'
echo 'claude stderr noise' >&2
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"pong"}]},"session_id":"S"}'
result='{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"pong","session_id":"S","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
if [ -n "$HANG" ]; then
  trap 'echo "$result"; exit 0' INT
  sleep 30 >/dev/null 2>&1 &
  wait $!
fi
if [ -z "$NO_RESULT" ]; then echo "$result"; fi
exit "${EXIT_CODE:-0}"
`

	if err := os.WriteFile(f.binary, []byte(script), 0o700); err != nil { //nolint:gosec // test helper must be executable
		t.Fatal(err)
	}

	return f
}

const wantResult = "pong"

func collect(events <-chan agent.Event) []agent.Event {
	var out []agent.Event
	for ev := range events {
		out = append(out, ev)
	}

	return out
}

func runFake(t *testing.T, env map[string]string, prompt string, ctx context.Context) (*agent.Turn, []agent.Event, error) { //nolint:revive // ctx last keeps the call sites short in this helper-only file
	t.Helper()

	fk := fakeClaude(t)

	env["ARGV_FILE"] = fk.argvFile
	env["STDIN_FILE"] = fk.stdinFile

	spec := &agent.Spec{SessionID: "S", Prompt: prompt, WorkDir: t.TempDir(), Env: env}
	a := claudecode.New(claudecode.Options{Binary: fk.binary})

	events := make(chan agent.Event, 64)
	turn, err := a.Run(ctx, spec, agent.HostExec, events)
	close(events)

	return turn, collect(events), err
}

func lastEvent(t *testing.T, events []agent.Event) agent.Event {
	t.Helper()

	if len(events) == 0 {
		t.Fatal("no events recorded")
	}

	return events[len(events)-1]
}

func countKinds(events []agent.Event) map[agent.EventKind]int {
	counts := map[agent.EventKind]int{}
	for _, ev := range events {
		counts[ev.Kind]++
	}

	return counts
}

func TestRunSuccess(t *testing.T) {
	t.Parallel()

	turn, events, err := runFake(t, map[string]string{}, "ping", t.Context())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if !turn.Succeeded() || turn.ResultText != wantResult || turn.CostUSD != 0.01 || turn.ExitCode != 0 {
		t.Errorf("turn = %+v", turn)
	}

	want := map[agent.EventKind]int{agent.EventStream: 3, agent.EventStderr: 1, agent.EventExit: 1}
	if got := countKinds(events); !reflect.DeepEqual(got, want) {
		t.Errorf("event kinds = %v, want %v", got, want)
	}

	if last := lastEvent(t, events); last.Kind != agent.EventExit || last.Payload != "0" {
		t.Errorf("last event = %+v", last)
	}
}

func TestRunLongPromptViaStdin(t *testing.T) {
	t.Parallel()

	prompt := strings.Repeat("y", 150*1024)
	env := map[string]string{}

	turn, _, err := runFake(t, env, prompt, t.Context())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if turn.ResultText != wantResult {
		t.Errorf("turn = %+v", turn)
	}

	got, err := os.ReadFile(env["STDIN_FILE"])
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != prompt {
		t.Errorf("stdin got %d bytes, want %d", len(got), len(prompt))
	}

	argv, err := os.ReadFile(env["ARGV_FILE"])
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(argv), prompt[:100]) {
		t.Error("long prompt leaked into argv")
	}
}

func TestRunNoResult(t *testing.T) {
	t.Parallel()

	_, events, err := runFake(t, map[string]string{"NO_RESULT": "1", "EXIT_CODE": "3"}, "ping", t.Context())
	if !errors.Is(err, agent.ErrNoResult) {
		t.Fatalf("Run = %v, want ErrNoResult", err)
	}

	if !strings.Contains(err.Error(), "exit 3") || strings.Contains(err.Error(), "%!w") {
		t.Errorf("error should carry the exit code and nothing malformed: %v", err)
	}

	if last := lastEvent(t, events); last.Kind != agent.EventExit || last.Payload != "3" {
		t.Errorf("last event = %+v", last)
	}
}

func TestRunInterruptStillYieldsResult(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	turn, _, err := runFake(t, map[string]string{"HANG": "1"}, "ping", ctx)
	if err != nil {
		t.Fatalf("Run after interrupt: %v", err)
	}

	if turn.ResultText != wantResult {
		t.Errorf("turn = %+v", turn)
	}
}
