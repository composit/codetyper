package logging_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/logging"
)

func TestContextHandlerAddsRunScopedAttrs(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	logger := slog.New(logging.NewContextHandler(slog.NewTextHandler(&buf, nil)))

	ctx := logging.WithRunID(t.Context(), "run-1")
	ctx = logging.WithStepID(ctx, "step-7")

	logger.InfoContext(ctx, "hello")

	out := buf.String()
	if !strings.Contains(out, "run_id=run-1") {
		t.Errorf("output missing run_id: %s", out)
	}

	if !strings.Contains(out, "step_id=step-7") {
		t.Errorf("output missing step_id: %s", out)
	}
}

func TestContextHandlerEmptyContext(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	logger := slog.New(logging.NewContextHandler(slog.NewTextHandler(&buf, nil)))

	logger.InfoContext(t.Context(), "hello")

	if out := buf.String(); strings.Contains(out, "run_id") || strings.Contains(out, "step_id") {
		t.Errorf("output unexpectedly contains run attrs: %s", out)
	}
}

func TestParseLevel(t *testing.T) {
	t.Parallel()

	cases := map[string]slog.Level{
		"":        slog.LevelInfo,
		"debug":   slog.LevelDebug,
		"INFO":    slog.LevelInfo,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
	}

	for name, want := range cases {
		got, err := logging.ParseLevel(t.Context(), name)
		if err != nil {
			t.Errorf("ParseLevel(%q): %v", name, err)
		}

		if got != want {
			t.Errorf("ParseLevel(%q) = %v, want %v", name, got, want)
		}
	}

	if _, err := logging.ParseLevel(t.Context(), "loud"); err == nil {
		t.Error("ParseLevel(loud): want error, got nil")
	}
}
