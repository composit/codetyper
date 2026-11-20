# codetyper

A personal software factory. Triggers hand structured tasks to Typers; each
Typer runs a config-defined workflow (agentic and deterministic steps) in its
own container against a repo, asks for help when it needs it, and records
cost and outcome metrics so the factory can later tune itself.

## Layout

```
cmd/codetyper/      cobra CLI: serve | run | runs | logs | inbox | answer | version
internal/config/    ~/.config/codetyper/config.yaml and CODETYPER_* env
internal/store/     SQLite (modernc.org/sqlite, WAL) with embedded migrations
internal/task/      the task contract every trigger hands in
internal/logging/   slog handler that adds run/step ids from the context
internal/version/   build version stamped in with -ldflags -X
```

## Development

```
just format   # gofumpt + goimports
just test     # unit tests
just lint     # golangci-lint + nilaway
just build    # static binary in build/
```

Feature work happens in `trees/<branch>` worktrees off the bare `repo.git`.
