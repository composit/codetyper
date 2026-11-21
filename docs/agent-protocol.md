# Headless Claude Code: what the driver relies on

What slice 2 learned by running `claude -p` through `codetyper step` on the
workstation (Claude Code 2.1.327, 2026-11-20, haiku, the operator's user settings).
Everything marked *observed* came from raw `stream-json` lines recorded in the
`events` table; everything marked *help* comes from `claude --help`. Items
still open are listed at the end. Re-run the probes with
`codetyper step --raw` after a Claude Code upgrade.

## Invocation

```
claude -p <prompt> --output-format stream-json --verbose \
  --session-id <uuid> | --resume <uuid> \
  --model M --effort E --max-budget-usd B --max-turns N [--json-schema '<json>'] \
  --permission-mode acceptEdits --permission-prompts host \
  --permission-prompt-tool mcp__codetyper__permission \
  --mcp-config '{"mcpServers":{"codetyper":{"type":"http","url":"http://127.0.0.1:PORT/mcp","headers":{"Authorization":"Bearer <per-run token>"}}}}' \
  --strict-mcp-config --disallowedTools AskUserQuestion [--allowedTools a,b] [--settings file-or-json] \
  [--append-system-prompt ...]
```

- The prompt is a positional argument. Linux caps one argument at 128 KiB, so
  the driver feeds prompts over 96 KiB on stdin instead (`claude -p < file` is
  the documented form). Variadic flags (`--allowedTools`, `--disallowedTools`,
  `--mcp-config`) are passed one comma-joined argument each so they cannot
  swallow the prompt.
- `--session-id` accepts a UUIDv7; the `init` and `result` lines echo it, so the
  factory can choose ids up front and `--resume` them later (*observed*).
- `--effort` takes low, medium, high, xhigh, max; `--max-budget-usd` and
  `--json-schema` are `--print`-only (*help*).
- `--permission-mode` choices are acceptEdits, auto, bypassPermissions, manual,
  dontAsk, plan. `--permission-prompts host|none` says who answers prompts under
  `--print`: the prompt tool, or nobody (everything that would prompt is denied)
  (*help*). A user `defaultMode: plan` setting is overridden by the flag
  (*observed*: `init.permissionMode` = acceptEdits).
- Environment: `MCP_TOOL_TIMEOUT` (ms) bounds one MCP tool call and must exceed
  the question wait window; the driver sets it to the window plus one minute.
  Per the docs the HTTP MCP transport also has a five-minute idle timeout that
  only progress notifications reset, and long calls can be moved to background
  tasks (losing their result), so the driver sets
  `CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT=0` and `CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS=0`;
  `CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=60000` keeps `-p` from waiting up to
  ten minutes for background work after the result. `ANTHROPIC_API_KEY`, when
  set, beats the OAuth token under `-p`; the container environment never
  carries it. `DISABLE_AUTOUPDATER=1` keeps the step from updating the CLI. The
  subscription token from `claude setup-token` goes in `CLAUDE_CODE_OAUTH_TOKEN`;
  the 2.1.327 binary lists it among its credential sources ("from
  CLAUDE_CODE_OAUTH_TOKEN") next to `CLAUDE_CODE_OAUTH_TOKEN_FILE`, which would
  let a step read the token from a read-only mount instead of its environment.
  Exercising either inside a container is a slice 3/7 item because the token
  has to be minted interactively. `CLAUDE_CONFIG_DIR` relocates `~/.claude`.

## Stream-json lines (observed)

One JSON object per stdout line. Types seen, in order:

| type | subtype | notes |
|---|---|---|
| `system` | `hook_started`, `hook_response` | user-level SessionStart hooks run under `-p` too; the container settings variant has none |
| `system` | `init` | `cwd`, `session_id`, `tools`, `mcp_servers` (name + status), `model`, `permissionMode`, `claude_code_version`, ... |
| `assistant` | | `message.content[]` of `text` / `tool_use` blocks, `message.usage` per call |
| `user` | | `tool_result` blocks |
| `rate_limit_event` | | `rate_limit_info.unifiedWindows.{five_hour,seven_day}.utilization`; a free utilisation metric |
| `result` | see below | always last; the driver parses only this one |

`result` fields used by the driver: `subtype`, `is_error`, `result` (text),
`errors[]` (error subtypes), `session_id`, `total_cost_usd`, `num_turns`,
`duration_ms`, `duration_api_ms`, `stop_reason` (`end_turn`, or null when the
turn did not finish), `terminal_reason` (documented loop-end cause:
`completed`, `max_turns`, `budget_exhausted`, `tool_deferred`, `api_error`;
preferred over `stop_reason` when present), `usage.{input_tokens,output_tokens,cache_read_input_tokens,
cache_creation_input_tokens}`, `modelUsage.<model>.{inputTokens,outputTokens,
cacheReadInputTokens,cacheCreationInputTokens,costUSD,contextWindow}`,
`permission_denials[].{tool_name,tool_use_id,tool_input}`, `structured_output`.
Subtypes seen: `success`, `error_during_execution` (after SIGINT). The help and
the plan also name `error_max_turns` and `error_max_budget_usd`; the parser
treats any `is_error` result as a failed turn whatever the subtype.

## Cost accounting (observed, corrected)

- A one-word haiku reply costs $0.004 to $0.007; the first call in a fresh
  directory writes ~32k cache tokens, later ones mostly read cache.
- **A resumed session reports the session's running total in
  `total_cost_usd` (and `modelUsage`), while `usage` and `num_turns` are
  per invocation.** Measured on one session resumed twice:

  | invocation | `total_cost_usd` | `num_turns` | cache read / write |
  |---|---|---|---|
  | new | $0.0066 | 1 | 0 / 32,814 |
  | `--resume` | $0.0102 | 1 | 15,741 / 17,138 |
  | `--resume` | $0.0105 | 1 | 32,832 / 112 |

  The third invocation's own work is ~33k cache reads, far less than $0.01,
  so the figure is cumulative. (An earlier version of this document read the
  numbers as per-invocation; it had the cache rates wrong.) The runner
  therefore charges a resumed attempt the increase over the session's
  earlier attempts, clamped at zero because a killed run does not save its
  totals. `--max-budget-usd` applies to the new invocation only.
- `--json-schema` adds a turn: the France probe took 3 turns and $0.0102 where
  a plain answer takes 2. `structured_output` carries the object and `result`
  is empty.
- After SIGINT the `result` has `usage` all zero but `total_cost_usd` and
  `modelUsage` are populated, so the interrupted attempt is still billed
  correctly.

## Permission prompt tool (observed)

Claude Code calls the MCP tool named by `--permission-prompt-tool` with

```json
{"tool_name":"Write","input":{"file_path":"...","content":"hi\n"},"tool_use_id":"toolu_01SY..."}
```

(the same shape for an MCP tool: `tool_name` `mcp__codetyper__ask_user`,
`input` the tool's arguments). The tool answers with one text content block
holding JSON:

- `{"behavior":"allow","updatedInput":{...}}` — the call proceeds (the relay
  echoes the input back as `updatedInput`);
- `{"behavior":"deny","message":"..."}` — the call is refused, it appears in
  the result's `permission_denials`, and the agent read the message and
  reported "denied" without retrying.

With `--permission-prompts none` (no tool) the same call is denied
automatically with the same `permission_denials` entry.

### What reaches the tool at all

This matters more than the tool's shape:

- Read-only Bash (`ls -la`) never prompts in any mode.
- `acceptEdits` also approves ordinary filesystem commands (`touch` ran without
  a prompt), not only Edit/Write.
- With the user setting `sandbox.autoAllowBashIfSandboxed: true`, which the operator's
  settings and every `settings.<project>.json` variant carry, **sandboxed Bash
  never prompts**: `touch` ran even while the relay was denying everything.
  Passing `--settings '{"sandbox":{"autoAllowBashIfSandboxed":false}}'` did not
  change that; whether `--settings` loses to the user file here or the
  approval happens elsewhere is still open.
- `Write` under `manual` mode prompts and reaches the tool (allow and deny both
  behaved as above).
- MCP tool calls prompt unless pre-allowed: `--allowedTools
  mcp__codetyper__ask_user` removed the round trip for `ask_user`.
- `auto` mode's classifier approved `git config user.name ...` on its own,
  never consulting the tool. The factory keeps `acceptEdits` plus explicit
  allow rules for predictability.

Consequence for the design: inside a step container, Bash is governed by
Claude Code's sandbox (bubblewrap, `enableWeakerNestedSandbox`) and the
container's mounts, not by the prompt tool; the tool governs the rest (edits
outside acceptEdits, web access, MCP tools). Whether to flip
`autoAllowBashIfSandboxed` off in `settings.codetyper.json` and route Bash
through the factory's policy is a decision for the operator (see the slice 2 recap).

## ask_user (observed)

An MCP tool call that blocks for 75 s completes normally with
`MCP_TOOL_TIMEOUT=960000`; the agent used the answer and the whole turn took
1m17s with 1.9 s of API time. The default timeout without the variable was not
measured; the driver always sets it.

## Stopping a turn (observed)

- SIGINT to `claude`: it emits a `result` with `subtype: error_during_execution`,
  `is_error: true`, `errors: ["[ede_diagnostic] ..."]`, a populated
  `total_cost_usd`, and exits 0. The driver records the turn as failed with its
  cost.
- SIGTERM: exit 143 with no `result` line; cost unknown. The driver returns
  `ErrNoResult`. Never stop a Typer with SIGTERM; `podman kill --signal INT`
  (or SIGINT to the attached `podman run`, which proxies it) is the way.
- A Bash `sleep` as a foreground command is refused by the Bash tool itself
  before any permission check ("the harness blocked ..."), so it is useless as
  a long-running probe; a long generation works.

## Container plumbing (observed, slice 3)

`codetyper step --exec podman --repo example` created
`~/repos/example/trees/factory/step-<id>` from local `main` (the fetch over
SSH failed in BatchMode with the passphrase-protected key, as expected on the
workstation, and was correctly non-fatal), started `localhost/example-dev`
with the repo, docs and `~/.claude` volume mounts, and removed the worktree
and branch afterwards. The run itself failed inside the container with
`error: unknown option '--permission-prompts'`: that image was built four
months ago and its Claude Code predates the flag. **Project images must carry
a Claude Code with `--permission-prompts`** (2.1.3xx); `just build` in the
project directory refreshes them. The driver's argv is otherwise identical on
the host and in the container.

## Where the docs and the probes disagree

Checked against the official docs (code.claude.com, 2026-11-20) after the
probes:

- The docs say environment-variable references in a remote MCP server's
  `headers` expand to empty. The probe with `Authorization: Bearer
  ${CODETYPER_RELAY_TOKEN}` in `--mcp-config` authenticated against the relay
  and completed an `ask_user` round trip on 2.1.327, so the driver keeps the
  token out of argv this way. If a later version stops expanding it, the
  `system/init` line lists the server as not connected; the driver now logs
  that and records it as a stderr event.
- The docs say a resumed session's cost is cumulative; the probes first
  suggested otherwise and a second measurement confirmed the docs (table
  above).
- The permission prompt tool's arguments (`tool_name`, `input`,
  `tool_use_id`) are not documented; the probes and the binary agree.
- Version floors from the docs: `--permission-prompts` 2.1.259, `-p`
  starting in manual mode 2.1.302, cumulative resumed totals 2.1.277.

## Still open (container slices)

- `CLAUDE_CODE_OAUTH_TOKEN` in a container on the host: expiry, rate limits,
  and that no `~/.claude/.credentials.json` is needed.
- Whether `--security-opt unmask=/proc/*` is still required alongside
  `enableWeakerNestedSandbox` for bubblewrap inside the container.
- The precedence question around `--settings` and `autoAllowBashIfSandboxed`.
- The `PreToolUse` hook `defer` alternative for questions (documented; not
  exercised because the blocking MCP call worked).
