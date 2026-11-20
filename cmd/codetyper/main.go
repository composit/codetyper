// Package main is the codetyper CLI: the factory daemon (serve) and the
// commands that talk to it or to its database directly.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := newRootCmd().ExecuteContext(ctx); err != nil {
		slog.ErrorContext(ctx, "codetyper failed", "error", err)

		return 1
	}

	return 0
}
