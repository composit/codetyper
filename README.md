# codetyper

A personal software factory. Triggers hand structured tasks to Typers; each
Typer runs a config-defined workflow (agentic and deterministic steps) in its
own container against a repo, asks for help when it needs it, and records
cost and outcome metrics so the factory can later tune itself.

## Layout

```
cmd/codetyper/        cobra CLI: serve | run | runs | step | logs | inbox | answer | version
internal/agent/       Agent interface, Spec/Turn/Event types, host executor; fake/ for tests
internal/agent/claudecode/  headless Claude Code driver: argv, stream-json parser, process runner
internal/relay/       MCP server the agent reaches over loopback: ask_user + permission tool
internal/typer/       per-step podman containers, mount sets, agent environment
internal/config/      ~/.config/codetyper/config.yaml and CODETYPER_* env
internal/store/       SQLite (modernc.org/sqlite, WAL) with embedded migrations
internal/task/        the task contract every trigger hands in
internal/logging/     slog handler that adds run/step ids from the context
internal/version/     build version stamped in with -ldflags -X
docs/agent-protocol.md  what the driver relies on, learned from raw protocol lines
```

## Development

```
just format   # gofumpt + goimports
just test     # unit tests
just lint     # golangci-lint + nilaway
just build    # static binary in build/
```

Feature work happens in `trees/<branch>` worktrees off the bare `repo.git`.
