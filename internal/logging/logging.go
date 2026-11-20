// Package logging provides a slog handler that enriches log records with the
// run and step ids carried on the context, so every line the factory emits
// while working on a run can be traced back to it.
package logging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

type (
	runIDKey  struct{}
	stepIDKey struct{}
)

// ErrUnknownLevel is returned by ParseLevel for a level name it does not know.
var ErrUnknownLevel = errors.New("unknown log level")

// WithRunID returns a context carrying the run id for the handler to log.
func WithRunID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, runIDKey{}, id)
}

// WithStepID returns a context carrying the step id for the handler to log.
func WithStepID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, stepIDKey{}, id)
}

// RunID returns the run id carried on ctx, if any.
func RunID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(runIDKey{}).(string)

	return id, ok
}

// StepID returns the step id carried on ctx, if any.
func StepID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(stepIDKey{}).(string)

	return id, ok
}

// ParseLevel maps debug|info|warn|error (any case) to a slog.Level.
func ParseLevel(_ context.Context, name string) (slog.Level, error) {
	switch strings.ToLower(name) {
	case "debug":
		return slog.LevelDebug, nil
	case "info", "":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("%w: %q", ErrUnknownLevel, name)
	}
}

// ContextHandler wraps an slog.Handler and adds run_id and step_id from the
// context to every record.
type ContextHandler struct {
	inner slog.Handler
}

// NewContextHandler returns a ContextHandler wrapping inner.
func NewContextHandler(inner slog.Handler) *ContextHandler {
	return &ContextHandler{inner: inner}
}

// Enabled reports whether the inner handler handles records at the given level.
func (h *ContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

// Handle adds run-scoped attributes from the context and delegates to the inner handler.
func (h *ContextHandler) Handle(ctx context.Context, r slog.Record) error { //nolint:gocritic // signature required by slog.Handler
	if runID, ok := RunID(ctx); ok {
		r.AddAttrs(slog.String("run_id", runID))
	}

	if stepID, ok := StepID(ctx); ok {
		r.AddAttrs(slog.String("step_id", stepID))
	}

	if err := h.inner.Handle(ctx, r); err != nil {
		return fmt.Errorf("inner handler: %w", err)
	}

	return nil
}

// WithAttrs returns a ContextHandler whose inner handler has the given attributes.
func (h *ContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &ContextHandler{inner: h.inner.WithAttrs(attrs)}
}

// WithGroup returns a ContextHandler whose inner handler uses the given group name.
func (h *ContextHandler) WithGroup(name string) slog.Handler {
	return &ContextHandler{inner: h.inner.WithGroup(name)}
}
