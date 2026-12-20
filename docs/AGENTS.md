# docs/AGENTS.md — local status handoff

Use this file for repo-local implementation status. Root `AGENTS.md` still owns global working rules.

## What is already implemented and working

- `karya` is a real Go CLI now, not a seed repo.
- Standard local workflow exists in `Taskfile.yml`: `fmt`, `test`, `vet`, `build`, `check`, plus VHS demo targets.
- CLI entrypoint is `cmd/karya/main.go`; command wiring lives in `lib/cli/`.
- Headless flows work: `karya --print`, `ask --print`, `--output-format text|json|stream-json`, `--resume`, `--continue`.
- Local session persistence works through `lib/session/`, `lib/persistence/jsonl/`, and `lib/events/`.
- MCP, skills, instructions, memory-path inspection, builtin tools, permissions, subagents, and background task plumbing all exist in the local runtime.
- TTY interactive mode uses the Bubble Tea REPL in `lib/cli/repl.go`; non-TTY input falls back to the plain scanner loop in `lib/cli/run_helpers.go`.

## Major work currently in progress

- Provider direction is moving toward **DeepSeek / Qwen / Mistral first** with a small UX surface: `provider.base_url` + `provider.api_key` + optional model/effort.
- `lib/providers/factory.go` already infers OpenAI-compatible providers from `base_url`, and `lib/providers/openai/` handles `/chat/completions`, streaming, and `/models`.
- This is not fully converged yet: `README.md` and spec `015` point toward the new direction, but `lib/config/config.go` and `.env.example` still carry Anthropic-flavored defaults. If you touch provider/config UX, align all three together.

## TUI status

- The TUI is functional today: transcript cards, streaming assistant deltas, slash commands, resume, footer/status line, task panel, and ctrl+c cancel all work.
- It is **still not Claude-like enough**. Main gaps:
  - no real permission/approval interaction surface yet
  - tool/task activity is mostly rendered as text rows, not richer inline UX
  - slash-command coverage is useful but still narrow/local-command oriented
  - overall layout/composer/status polish is thinner than Claude Code

## Blocked or intentionally deferred

- **Remote/cloud sessions are deferred and out of scope.** See `docs/specs/014-remote-cloud-session-parity-spike.md`.
- Current sessions are local JSONL only; there is no `lib/remote` package, no cloud attach/resume path, and no remote permission bridge.
- Background task state is process-local in `lib/tasks/`; it is for local UX, not remote/cloud orchestration.

## Key files and packages

- `cmd/karya/main.go` — binary entrypoint
- `lib/cli/` — Cobra commands, interactive entry, REPL/TUI
- `lib/agentloop/` — prompt execution loop
- `lib/session/`, `lib/persistence/jsonl/`, `lib/events/` — transcript/session model
- `lib/providers/` — provider factory, gateway transport, Anthropic and OpenAI-compatible adapters
- `lib/tools/`, `lib/toolexec/`, `lib/permissions/` — builtin tool definitions and execution boundary
- `lib/mcp/` — MCP client/server support
- `lib/skills/`, `lib/instructions/`, `lib/memory/` — local discovery and memory-path behavior
- `lib/subagents/`, `lib/tasks/`, `lib/worktree/` — subagent/background task plumbing
- `docs/specs/010`, `012`, `014`, `015` — interactive UX, task UX, remote defer, provider direction

## VHS / demos

- VHS harness lives in `vhs/`.
- Demo targets exist in `Taskfile.yml`: `demo:vhs:build`, `demo:vhs:headless`, `demo:vhs:interactive`, `demo:vhs:run`.
- Tapes live in `vhs/tapes/headless-print.tape` and `vhs/tapes/interactive-ui.tape`.
