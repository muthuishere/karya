# Product Requirements Document: Karya

## 1. Purpose

`karya` is a Go port and product re-interpretation of the reference `cli-agent` source snapshot at `../references/cli-agent`. It should deliver a Claude Code-style agent CLI as a modular Go monolith: one binary, clear internal package boundaries under `lib/`, Taskfile-first workflows, file-backed sessions, MCP support, local skills, tool execution, and headless automation.

This is not a line-by-line TypeScript translation. The Go product must preserve the runtime contracts and user workflows that matter while using idiomatic Go boundaries, tests, and operational defaults.

## 2. Reference Summary

The reference project is source-only in this workspace: it contains `src/` but no root `package.json`, lockfile, Taskfile, README, or visible test tree.

Key reference behavior:

- Interactive terminal agent by default, with `--print` for non-interactive/scripted use.
- One CLI/runtime combining chat, code editing, shell execution, web/MCP tools, skills, plugins, memory, session resume, worktrees, remote sessions, and auth.
- JSONL transcript persistence under a config-home `projects` tree.
- A `QueryEngine` conversation core with one engine per conversation and persistent message/cache/usage state across turns.
- A rich tool model with schemas, permission checks, progress, read-only/destructive metadata, and structured results.
- MCP client support and MCP server mode that exposes local tools over stdio.
- Skills loaded as command-like prompt modules from user/project/policy/plugin/bundled/MCP sources.

Primary reference files:

- `src/entrypoints/cli.tsx`
- `src/main.tsx`
- `src/commands.ts`
- `src/QueryEngine.ts`
- `src/query.ts`
- `src/Tool.ts`
- `src/tools.ts`
- `src/entrypoints/mcp.ts`
- `src/services/mcp/*`
- `src/skills/loadSkillsDir.ts`
- `src/tools/AgentTool/*`
- `src/tools/SkillTool/*`
- `src/utils/sessionStorage.ts`
- `src/memdir/*`

Implementation specs live in `docs/specs/README.md`. Use those specs for build sequencing and acceptance criteria before writing code.

## 3. Product Goals

1. Provide a Go-native agent CLI that can run interactively and headlessly.
2. Preserve core CLI compatibility where it matters: prompt input, `--print`, stream JSON, resume/continue, model/effort, permissions, tools, MCP config, settings, and extra working directories.
3. Support local coding-agent workflows: reading/searching files, editing files, shell commands, task planning, subagents, skills, MCP tools/resources, memory, and session resume.
4. Make operational flows reproducible through Taskfile targets from day one.
5. Keep the codebase maintainable as a modular monolith: one deployable binary, separately testable `lib/` packages.
6. Prefer boring Go and explicit contracts over framework-heavy abstractions.

## 4. Non-Goals

- Do not recreate the React/Ink UI component tree in the first phase.
- Do not support every internal/gated reference feature in v1.
- Do not implement remote cloud sessions before local sessions are stable.
- Do not add plugin marketplaces before local skills and MCP are reliable.
- Do not make hidden network calls or read secrets during tests.
- Do not use `.env` files as test fixtures; tests should use `t.Setenv` and temp directories.

## 5. Target Users

- Muthu and other engineers who want a local Go-based coding-agent CLI.
- Automation scripts that need headless agent runs with streamable output.
- Agent tooling developers who need MCP server/client behavior in a single binary.
- Power users who want project skills, persistent memory, and resumable sessions.

## 6. Core User Workflows

### 6.1 Interactive Agent Session

User runs:

```bash
karya
```

The CLI opens an interactive terminal session in the current working directory. The user can chat, ask for code changes, approve tool calls, invoke slash commands, and resume later.

Acceptance criteria:

- Starts without requiring a project config file.
- Loads user/project settings safely.
- Shows useful startup errors for missing auth/config.
- Persists the transcript as JSONL.
- Supports interruption and graceful exit.

### 6.2 Headless Print Mode

User runs:

```bash
karya --print "summarize this repo"
```

Acceptance criteria:

- Runs one prompt and exits.
- Supports `--output-format text|json|stream-json`.
- Supports `--input-format text|stream-json`.
- Writes machine-readable events in stream JSON mode.
- Returns non-zero on unrecoverable errors.

### 6.3 Resume And Continue

User runs:

```bash
karya --resume <session-id>
karya --continue
```

Acceptance criteria:

- Lists or resolves recent sessions from config storage.
- Rehydrates transcript state and relevant metadata.
- Preserves parent/child session relationships for subagents.
- Handles missing/corrupt transcript files with actionable errors.

### 6.4 Tool Use

The model can request tools for local work.

MVP built-in tools:

- file read
- file write
- file edit
- glob
- grep
- shell command
- todo/task plan
- ask user question
- MCP tool call
- list/read MCP resources
- skill invocation
- subagent spawn

Acceptance criteria:

- Tools declare JSON schemas.
- Tool calls pass through permission checks.
- Read-only tools can run concurrently when safe.
- Mutating/destructive tools run serially.
- Tool results are persisted into the transcript.
- Large outputs are truncated or written to artifact files with clear read-back instructions.

### 6.5 MCP Client

User configures MCP servers in `.mcp.json` or settings.

Acceptance criteria:

- Supports at least stdio and streamable HTTP in v1.
- Normalizes tool names as `mcp__server__tool`.
- Lists tools/resources/prompts.
- Calls MCP tools through the same internal `Tool` abstraction as built-ins.
- Handles authentication-needed and connection-failed states clearly.

### 6.6 MCP Server Mode

User runs:

```bash
karya mcp serve
```

Acceptance criteria:

- Serves local Go tools over MCP stdio.
- Implements list tools and call tool.
- Uses non-interactive permission defaults.
- Produces MCP-compliant error results.

### 6.7 Skills

Skills are markdown folders/files with frontmatter and instructions. They are loaded from the standard Claude and cross-agent skill locations, plus MCP-provided skills/prompts.

Acceptance criteria:

- Loads `SKILL.md` frontmatter and markdown body.
- Supports name, description, when-to-use, allowed tools, model, effort, and execution context.
- Does not allow unsafe inline shell execution from MCP-sourced skills.
- Skill load failures are surfaced but do not break CLI startup.
- Skills can be invoked by the model through `SkillTool` and by user slash command where appropriate.
- Loads global skills from both `~/.agents/skills` and `~/.claude/skills`.
- Loads project-local skills from both `<repo>/.agents/skills` and `<repo>/.claude/skills`.
- Loads MCP-provided skills/prompts into the same discovery path after local skill roots.
- Dedupes skills by canonical path and skill name; project-local skills override global skills with the same name.

### 6.8 Subagents

The CLI can spawn focused subagents for bounded tasks.

Acceptance criteria:

- Supports synchronous subagent execution first.
- Adds background subagents after transcript/session output is stable.
- Records subagent transcripts as sidechains.
- Carries permission mode and working directory explicitly.
- Returns concise status and result summaries to the parent session.

## 7. CLI Surface

MVP flags:

- `--print`, `-p`
- `--output-format text|json|stream-json`
- `--input-format text|stream-json`
- `--model`
- `--effort`
- `--permission-mode`
- `--allowed-tools`
- `--disallowed-tools`
- `--tools`
- `--mcp-config`
- `--settings`
- `--add-dir`
- `--resume`
- `--continue`
- `--bare`
- `--debug`
- `--verbose`

MVP subcommands:

- `mcp serve`
- `mcp list`
- `mcp add`
- `mcp remove`
- `skills list`
- `skills inspect`
- `session list`
- `session show`
- `session resume`
- `doctor`
- `version`

Slash commands in interactive mode should be implemented on top of the same command registry as subcommands where practical.

## 8. Configuration And Env

Default config home:

```text
~/.karya
```

Override:

```bash
KARYA_CONFIG_DIR=/path/to/config
```

The CLI must support layered settings:

1. managed/policy settings
2. user settings
3. project settings
4. local project settings
5. CLI flags

Required env strategy:

- Commit `.env.example`.
- Ignore `.env` and `.env.*` except `.env.example`.
- Taskfile targets may load `.env` for local runs, but tests/build/check should not require secrets.
- Centralize env parsing in `lib/config`.

Initial env keys:

- `KARYA_CONFIG_DIR`
- `KARYA_LLM_BASE_URL`
- `KARYA_LLM_API_KEY`
- `KARYA_LLM_AUTH_HEADER`
- `KARYA_LLM_AUTH_SCHEME`
- `KARYA_MODEL`
- `KARYA_EFFORT`
- `KARYA_LOG_LEVEL`
- `KARYA_DEBUG`
- `VCR_RECORD`

### 8.1 LLM API Configuration

Karya v1 must keep login/provider configuration deliberately small. The user should only need:

- API base URL
- API key
- auth header name
- auth scheme

Examples:

```bash
# Anthropic-style gateway
KARYA_LLM_BASE_URL=https://api.anthropic.com
KARYA_LLM_API_KEY=...
KARYA_LLM_AUTH_HEADER=x-api-key
KARYA_LLM_AUTH_SCHEME=

# OpenAI-style gateway that accepts Anthropic-shaped requests behind the gateway
KARYA_LLM_BASE_URL=https://gateway.example.com/anthropic
KARYA_LLM_API_KEY=...
KARYA_LLM_AUTH_HEADER=Authorization
KARYA_LLM_AUTH_SCHEME=Bearer
```

Internally, Phase 1 sends Anthropic Messages-shaped requests. The external adapter layer exists so a gateway can expose OpenAI-style authentication without changing the agent loop or tool protocol.

The following reference auth/provider paths are intentionally out of scope for v1:

- OAuth login
- keychain lookup
- `apiKeyHelper`
- Bedrock
- Vertex
- Foundry
- Claude.ai subscriber auth
- custom header blobs
- remote session ingress auth
- file upload/download APIs
- provider-specific regional env vars

## 9. Persistence

Session persistence should use append-only JSONL.

Proposed layout:

```text
~/.karya/
├── config.json
├── projects/
│   └── <encoded-project-path>/
│       ├── sessions/
│       │   └── <session-id>.jsonl
│       ├── sidechains/
│       ├── artifacts/
│       └── memory/
│           └── MEMORY.md
└── logs/
```

Acceptance criteria:

- Every assistant/user/tool event written with stable IDs and timestamps.
- Resume does not require replaying unreadable artifact blobs inline.
- Large tool outputs can be stored as artifacts.
- Session files are flushed safely enough to survive process interruption.

## 10. Permissions And Safety

The product must preserve permission-first local agent behavior.

Modes:

- default
- plan
- accept-edits
- bypass-dangerously

Rules:

- File writes and shell commands require permission unless policy allows them.
- Destructive commands are detected and require explicit approval.
- Additional working directories are explicit.
- `vault/` and `.env` handling follows repo `AGENTS.md` rules.
- Bare mode disables optional discovery and background behavior.

## 11. Observability

MVP:

- structured logs to stderr or configured log file
- debug logs behind `--debug` or `KARYA_DEBUG`
- trace-style request/session IDs in logs
- clear tool start/end/error events in stream JSON mode

Later:

- OpenTelemetry traces/metrics package under `lib/observability`
- per-tool latency/cost metrics
- transcript-health diagnostics

## 12. Phased Delivery

### Phase 0: Spec And Skeleton

- PRD/TRD
- `Taskfile.yml`
- `.env.example`
- `.gitignore`
- `go.mod`
- empty package layout
- `karya version`
- `task check`

### Phase 1: Headless Core

- config loader
- model provider interface
- Anthropic provider
- session engine
- JSONL transcript store
- headless `--print`
- text and stream JSON output
- file read/glob/grep tools
- tests for config, transcript, and tool registry

### Phase 2: Tool Execution And Permissions

- shell tool
- file write/edit tools
- permission rules
- tool orchestration
- large output artifacts
- resume/continue

### Phase 3: MCP

- MCP config loader
- stdio client
- HTTP client
- MCP tool/resource adapters
- MCP server mode

### Phase 4: Skills And Memory

- skill loader and frontmatter parser
- global/project skills from `.agents/skills` and `.claude/skills`
- MCP-provided skills/prompts
- instruction discovery for both `AGENTS.md` and `CLAUDE.md`
- skill invocation tool
- memory directory and memory prompt injection

### Phase 5: Interactive UX

- terminal REPL
- slash commands
- approval prompts
- status/progress UI

### Phase 6: Subagents And Worktrees

- subagent tool
- sidechain transcripts
- background execution
- worktree isolation

### Phase 7: Plugins And Optional Future Remote Work

- plugin loading
- remote sessions only if explicitly requested later
- OAuth flows only if explicitly requested later
- marketplace integrations

## 13. Success Metrics

- `task check` passes locally.
- A headless prompt can run, call a read-only tool, persist transcript, and emit stream JSON.
- MCP stdio server mode exposes at least file read/glob/grep tools.
- Project skills can be loaded from `.agents/skills` and `.claude/skills`.
- Both `AGENTS.md` and `CLAUDE.md` instruction files are loaded when present.
- Resume works across process restarts.
- Tests cover config precedence, env parsing, transcript append/read, tool registry, permission checks, MCP name normalization, and skill frontmatter parsing.

## 14. Instruction Discovery

Karya reads both Claude-style and cross-agent instruction files. It should not force users to choose one convention.

Instruction sources:

- global Claude instructions: `~/.claude/CLAUDE.md`
- global agent instructions: `~/.agents/AGENTS.md` when present
- project and nested Claude instructions: `CLAUDE.md`
- project and nested agent instructions: `AGENTS.md`
- MCP-provided instructions, prompts, and skills when connected
- explicit CLI `--system-prompt` and `--append-system-prompt`

Ordering rules:

1. global files
2. project root files
3. nested directory files from repo root to current working directory
4. MCP-provided instructions/skills
5. explicit CLI system prompt flags

When both `CLAUDE.md` and `AGENTS.md` exist in the same directory, Karya reads both. `AGENTS.md` carries vendor-neutral rules; `CLAUDE.md` carries Claude-compatible or project-specific rules. Conflicts should be listed in debug output, and later/more local files win for operational instructions.

## 15. Open Questions

- Should config compatibility intentionally mirror `~/.claude`, or should this remain isolated under `~/.karya` with import commands?
- Should Karya later add native OpenAI Chat Completions/Responses payload support, or keep OpenAI compatibility at the gateway-auth layer only?
- Which TUI library should be used for interactive mode: Bubble Tea, tview, or a minimal readline loop first?
- Should plugin support preserve the reference plugin shape or use Go-native plugins/sidecar processes?

## 16. Current Scope Decision

Remote/cloud session work is currently out of scope for Karya unless explicitly requested later. The active parity target is the local CLI/runtime feature set: streaming runtime, Bubble Tea interactive UX, background task UX, MCP parity, builtin plugin registry, and the local specs that support those pieces.
