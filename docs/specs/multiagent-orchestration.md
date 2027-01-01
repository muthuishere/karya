# Spec: Multi-Agent Orchestration (Persistent Session Threads)

Status: draft · Owner: core/server, core/transcript, core/wire, term/internal/ui · Created: 2026-12-15

## Goal
Upgrade Karya's one-shot `task` subagents into **persistent, resumable, provider-agnostic agent threads** that work uniformly across **TUI, CLI (`karya thread ...`), HTTP/wire API (`karyad`), MCP (`karya mcp`), HTTP API models, ACP agents, and Exec CLIs**.

## Core Concepts
- **Coordinator (Primary Thread)**: the main session thread that plans, delegates, steers, and synthesizes.
- **Child Threads (Specialists / Workers)**: `0..N` named, context-isolated threads belonging to a session.
  - Stored under `<repo>/.karya/sessions/<session>/threads/<thread_id>.jsonl` with a manifest (`id`, `name`, `agent`, `model`, `harness`, `mode`, `status: running|idle|waiting_approval|archived|error`, `worktree`, `created_at`).
  - Persist across coordinator turns: sending a follow-up to an idle thread resumes its full prior conversation history.
  - Provider-agnostic: each thread resolves its own `Provider` via `fromRef`, so a single session can mix HTTP API models (`anthropic/...`, `google/...`, custom URLs), ACP agents (`claude`, `codex`, `opencode`), and Exec CLIs.

## Worker Styles

A thread declares one context style. The style changes what the worker inherits, not how it
is spawned, stopped, or resumed.

- **`fresh` (default)** — no conversation context; the prompt must be self-contained. Gets a
  copy of session context (rules/memory), filtered tools, and the definition's model.
  This is the safe default for independent work, second opinions, and isolation.
- **`fork`** — copies the coordinator's conversation and rendered system prompt at spawn.
  Uses the coordinator's exact tool list and model; model/effort overrides are ignored so
  the fork shares the prompt cache. The prompt is a directive, not a re-brief. The fork
  returns exactly one final report; the coordinator must not read its transcript mid-flight
  or predict its result, and a fork cannot fork again.
- **`observer`** — a read-only background watcher, auto-armed by an agent definition's
  observer list (max 4, no chaining). In v1, auto-arming applies to persistent session
  threads (main-session and one-shot `task` arming are deferred). It receives a capped,
  nonce-tagged digest of the observed worker's turns and reports only through its report
  tool. Its target is resolved from the pairing (the observed worker or the coordinator),
  never named by the observer. The expected steady state is silence. `observeSubagents`
  fans observation down with a depth cap. An observer that cannot pass the permission gate
  is not armed; it stops when the observed thread closes.
- **`workflow`** — a deterministic host script owns the plan; each `agent()` call is a fresh
  worker with a task and an optional output schema. Time and randomness are unavailable so
  the run can resume. The worker's final text is the script's return value; with a schema
  it must call a structured-output tool, and retries are capped. This is a host recipe over
  spawn/wait, not a second scheduler in Karya.

See `docs/research/subagent-styles.md` for the behavior notes behind these styles.

## Background, Notifications, And Resume

- Threads run in the background by default. A spawn returns immediately and the coordinator's
  turn ends; a later user-role message carries the completion. Foreground is opt-in and only
  when the very next action depends on the result.
- A foreground thread may auto-background after a delay so the user can keep working.
- A completion reports `completed`, `failed`, `killed`, or `blocked`, plus a summary, final
  result, and usage. It is not the user speaking and the coordinator never writes it.
- The coordinator must not poll, read a thread's transcript mid-flight, or predict its
  result. If the user asks early, report status instead.
- A background thread's output file is host-owned. It is not part of the coordinator's
  context; the notification/pull result is the interface.
- Threads are addressed by id or name. Names survive completion, and a send to an idle or
  finished thread resumes it from its stored transcript with full context.
- Stop is not delete: a stopped or interrupted thread keeps its transcript and can be
  continued.

## Optional Coordinator Mode

The main thread may run as a coordinator: it plans, delegates, synthesizes, and verifies;
threads do the work. In this mode the main prompt is replaced and the tool surface is
narrowed to the coordinator tools (`thread_spawn`, `thread_send`, `thread_list`,
`thread_read`, `thread_interrupt`, `thread_archive`, and `task_stop`; add host tool names
with `KARYA_COORDINATOR_EXTRA_TOOLS`). Threads are always async. The coordinator must
synthesize findings before directing follow-up (never "based on your findings, fix it")
and must turn worker results into user-facing progress.

When a worker stops at a permission gate and the user approves, the coordinator spawns a
**fresh** worker with the literal approved command; it must not relay the approval to the
preparing worker. Agent messages are never user consent. This mode is gated; the default
single-agent loop stays.

Implemented state:

- Opt in per session with `/coordinator on|off|status`, or make new sessions start in
  coordinator mode with `KARYA_COORDINATOR_MODE=1` (an explicit `/coordinator off` wins).
- Coordinator mode uses the standard tool loop even when the session selected freehand or
  codemode, and refuses ACP/exec providers that bring their own tools. Enabling requires
  worker threads (`thread_spawn` registered; not with `KARYA_SUBAGENTS=off`).
- The coordinator prompt/tools replace the session prompt and narrow the toolkit (no
  builtins, skills, deferred tools, or MCP). A worker thread spawned by the coordinator
  keeps its normal full tool surface.
- Mode is saved in the session prompt snapshot (`coordinator: true`) and restored on
  resume. Switching modes replaces the stored system prompt on OpenAI-style transcripts
  too, so the new profile applies on the next turn without `/clear`.

## Limits And Definitions

- A per-session cap on live threads (reference default 20) and a spawn-depth cap (default 3).
  Exceeding either is loud, never a silent fallback.
- Budgets cover turns, tokens, tool calls, wall time, children, and depth. A limit stop is
  explicit (`incomplete` plus the limit name), with partial work and transcript preserved.
- Agent definitions carry name, description, tools, model, effort, permission mode,
  isolation (`shared|worktree`), max turns, and the observer fields. Discovery order is
  managed/policy, user (`~/.karya/agents`), project (`.karya/agents`), plugin, built-in;
  duplicate names resolve by that order with a diagnostic.
- Parallel writers may request `isolation: worktree`; read-only workers share the workspace.

## Unified Control Surface (6 Verbs)
Exposed identically via **Coordinator tools**, **`karyad` wire/HTTP API**, **CLI (`karya thread ...`)**, and **MCP**:
1. `spawn` (`name`, `agent`, `model`, `harness`, `mode`, `style: fresh|fork`, `isolation: shared|worktree`, `prompt`, `background`) — create a child thread and start its first turn.
2. `send` (`thread`, `prompt`, `background`) — resume an idle thread or queue/steer a running thread.
3. `list` (`session`) — list threads with status, model, harness, elapsed time, and last activity.
4. `read` (`thread`, `tail`) — read a thread's latest reply or transcript tail.
5. `interrupt` (`thread`) — cancel a running thread's active turn without deleting its history.
6. `archive` (`thread`) — mark a thread archived and tear down its client/worktree (preserving transcript).

## Wire & Event Streams
- Add optional `ThreadID string` to `wire.Frame` (and `wire.Ask` so approval prompts identify which worker is asking).
- Emit thread lifecycle frames (`thread_created`, `thread_status`, `thread_archived`) on the session stream; clients may subscribe to the whole session or filter by `ThreadID`.
- Backwards-compatible: existing single-thread clients ignore `ThreadID`.

## Specialist Rosters, Permissions & Isolation
- Agent definitions in `~/.karya/agents/<name>.md` or `<repo>/.karya/agents/<name>.md` may declare `model`, `harness` (`standard|freehand|codemode`), `thinking`, `tools` allowlist, `mcp` subset, and `mode` (`read-only|default|bypass`).
- Parallel writers may request `isolation: worktree` (reusing `core/worktree`) so concurrent coding threads never race on the same files; read-only threads share the workspace with zero overhead.

## Phased Rollout
1. **Phase 1 (Core Threads)**: thread manifest + JSONL store (`core/transcript`), `ThreadID` on `wire.Frame`, `thread_*` coordinator tools (extending `task` with `thread` + `model` + `background`), unit & fake-provider tests.
2. **Phase 2 (CLI + API + MCP)**: `karya thread list|spawn|send|read|watch|stop|archive`, `karyad` HTTP endpoints, and MCP exposure so external CLI agents (Claude Code, Codex, Devin) can orchestrate Karya threads.
3. **Phase 3 (Worktree Isolation + TUI Switcher)**: `isolation: worktree` per thread, TUI `ctrl+a` / `←→` thread switcher with direct reply input, and optional post-turn `verify` outcome gate.

### Phase 1.5 (Styles, notifications, limits) — next

- Pin the completion notification contract (statuses, summary, result, usage) and the
  no-poll rule on top of the existing `[thread … finished]` injection.
- `style: fresh|fork` on `thread_spawn`; fork inherits conversation, exact tools, model, and
  cache; recursion guard.
- Auto-background for foreground threads after a delay.
- Live thread caps (concurrency + depth) and budget stops with explicit status/limit names.
- Behavior-only tests with a fake provider: fork context isolation, notification once per
  terminal state, resume after stop, cap refusal.

### Phase 3.5 (Observer workers)

- Observer fields on agent definitions (`observer`, `observerMessage`, `observeSubagents`),
  max 4, no chaining.
- A capped, nonce-tagged read-only digest per observed turn; delivery truncation is
  explicit.
- One report tool with target resolved from the pairing; steady-state silence.
- Permission-gated arming; stop the observer when the observed thread closes.
- Tests: observer sees a digest but cannot act, no report with no signal, report reaches
  the observed thread or coordinator, no observer-of-observer.

### Phase 4 (Workflow recipe)

- A host-side cookbook over spawn/wait: deterministic script, `parallel`/`pipeline`,
  schema-forced structured output, background run, resumable.
- No workflow engine, graph runtime, or second scheduler in Karya.

## Acceptance
- Coordinator can spawn 2+ specialist threads in parallel (different models/harnesses), wait or poll for completion, and send a follow-up message to an idle thread that retains its prior context.
- `karya thread list|send|read|stop|archive` works headlessly against a running `karyad`.
- Permission asks from a child thread carry `ThreadID` and route cleanly through the parent's ask bridge.
- A `fork` thread answers from the coordinator's context without the coordinator re-briefing it, and a second fork is refused.
- A background thread produces exactly one completion notification with status, summary, result, and usage; the coordinator never has to poll.
- A depth/concurrency/budget limit refuses loudly with the limit named, and the transcript survives.
- An observer stays silent when nothing is wrong, reports through its own tool when it is, and cannot spawn or modify files.
- Existing one-shot `task` calls remain 100% backwards-compatible.
