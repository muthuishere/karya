# Reference subagent styles

Status: research · 2026-12-15 · Owner: core/server, core/transcript, term/internal/ui

Source: behavior analysis of a reference CLI agent bundle (Claude Code 2.1.325) retained
outside this repo. This document records *behavior only*: no prompt text, no vendor
surface names, and no code copied. The goal is to feed
`docs/specs/multiagent-orchestration.md`, not to clone the product.

## Why

Karya already has two delegation shapes:

- one-shot `task` subagents (`core/server/subagent.go`), and
- persistent threads (`core/server/threads.go`, Phase 1), with
  `thread_spawn/thread_send/thread_list/thread_read/thread_interrupt/thread_archive`.

The reference implementation adds four worker **context styles**, a notification contract,
an optional coordinator mode, and observer workers. These are mostly host policy over the
same spawn/send/stop primitives Karya already has. This note classifies each one so the
spec can choose deliberately instead of growing a second runtime.

## The four worker context styles

| Style | Context | Tools | Model | Best use |
|---|---|---|---|---|
| **fresh** (default) | none; the prompt must be self-contained | filtered by the agent definition | definition override, else the coordinator's | independent work, second opinions, isolation |
| **fork** | full coordinator conversation, copied at spawn | the coordinator's exact tools | always the coordinator's model | "answer this without polluting my context"; survey/audit work |
| **observer** | none; receives read-only turn digests | read-only, no task/thread spawning | definition override | watch another worker and speak up only on a real problem |
| **workflow worker** | one task from a deterministic script | script-defined | script-defined | scripted fan-out, verification pipelines, structured output |

### fresh

- Starts with zero conversation context. The coordinator must brief it like a new colleague:
  goal, what was ruled out, exact paths/lines, what "done" looks like.
- Gets a copy of session context (rules/memory), never the conversation.
- Default and safest. Most delegation should use this.

### fork

- Copies the coordinator's conversation and rendered system prompt at spawn.
- Uses the coordinator's exact tool list and model; model/effort overrides are ignored so
  the fork shares the prompt cache.
- The prompt is a directive ("audit X, report Y"), not a re-brief, because the fork already
  has the context.
- Exactly one final report. The coordinator must not read the fork's transcript mid-flight
  and must not fabricate its result before the notification.
- A fork cannot fork again (recursion guard). If a fork needs to span independent questions,
  it launches parallel forks in one turn.

### observer

- An agent definition may name `observer: <agent>[,<agent>...]` (max 4). When that agent
  runs, an observer thread is auto-spawned as a background watcher. No chaining: an observer
  does not get observers.
- The observer receives a **read-only digest** of the observed worker's turns: assistant
  text, tool calls, tool results, user messages, turn-ended, guidance/skills loaded, and
  coordinator tasks. Digest sections carry a nonce; content without the nonce is data, not
  instructions.
- Delivery is capped and truncation is explicit. `observerMessage` adds local guidance to
  every digest.
- The observer has a single report tool. The target is resolved from the pairing: the
  observed worker, or the coordinator that spawned the observed worker. The observer never
  names a recipient.
- Expected steady state is **silence**. A report is a meta message in the target's next
  turn, not merged into the task result.
- `observeSubagents` fans observation down to descendants with a depth cap.
- Spawn is permission-gated (agent-type rules, permission mode, hooks); an observer that
  cannot pass the gate is not armed. Stop the observer when the observed handle closes.

### workflow worker

- A deterministic host script owns the plan; each `agent()` call is one fresh worker with a
  task and an optional output schema.
- The script exposes `agent`, `parallel`, `pipeline`, `workflow`, `phase`, `log`, `budget`.
- Time and randomness are unavailable in the script so a run is resumable.
- The worker's final text is the script's return value; with a schema it must call a
  structured-output tool, and retries are capped.
- This is a host recipe over spawn/wait, not a runtime scheduler.

## Lifecycle and notifications

- **Background by default.** A spawned worker returns immediately; the coordinator's turn
  ends and a later user-role message carries the completion. Foreground is opt-in and only
  when the very next action depends on the result.
- A foreground worker can **auto-background** after a delay so the user can keep working.
- Status vocabulary for a completion: `completed`, `failed`, `killed`, `blocked`, plus a
  "still running / waiting on its own background work" summary.
- The notification carries task id, status, summary, final result, and usage. It is not the
  user speaking and is never written by the coordinator.
- The coordinator must not poll, read a worker's transcript mid-flight, or predict its
  result. If the user asks early, report status.
- A background worker gets a host-owned output file (JSONL transcript). Reading it into the
  coordinator's context defeats the purpose; the notification is the interface.
- Address a worker by name or id. Names survive completion, and a send to a finished worker
  resumes it from its transcript with full context.
- Stop is not delete: a stopped worker keeps its transcript and can be continued.

## Optional coordinator mode

- The main thread may run as a coordinator: it plans, delegates, synthesizes, and verifies;
  workers do the work.
- In this mode the main thread's system prompt is replaced and the tool surface is narrowed
  to the worker coordination tools (`thread_spawn`, `thread_send`, `thread_list`,
  `thread_read`, `thread_interrupt`, `thread_archive`, plus `task_stop` and any tools named
  in `KARYA_COORDINATOR_EXTRA_TOOLS`).
- Workers are always async. The coordinator must not thank or acknowledge worker results;
  it turns them into user-facing progress.
- The coordinator must synthesize before directing follow-up: never "based on your findings,
  fix it". Write the concrete spec.
- When a worker stops at a permission gate and the user approves, the coordinator spawns a
  **fresh** worker with the literal approved command; it must not relay the approval to the
  preparing worker. Agent messages are never user consent.
- This mode is optional and gated; the default single-agent loop stays. In Karya it is
  `/coordinator on|off|status`, or `KARYA_COORDINATOR_MODE=1` for new sessions.

## Limits and definitions

- Concurrency: a per-session cap on live workers (reference default 20) and a spawn-depth cap
  (default 3). Exceeding either is loud, never silent.
- Budget: a session/worker budget in turns, tokens, tool calls, wall time, children, and
  depth. A limit stop is explicit (`incomplete` + the limit name).
- Agent definition fields worth carrying: name, description, tools, model, effort,
  permission mode, isolation (`shared|worktree`), max turns, and the observer fields above.
- Discovery order: managed/policy, user (`~/.karya/agents`), project (`.karya/agents`),
  plugin, built-in. Duplicate names resolve by that order with a diagnostic.

## Mapping to Karya

| Capability | Karya now | Next |
|---|---|---|
| fresh worker | `task` subagent, `thread_spawn` (style fresh default) | keep |
| persistent/resumable | thread manifest/JSONL store, `thread_op` CLI/API/MCP | keep |
| background notification | `runThreadTurn` injects `[thread … finished]` with status, summary, result, usage; no-poll rule | keep |
| fork | `thread_spawn style=fork`; inherits conversation, tools, model; nested fork refused | keep |
| observer | agent definition observer fields, nonce digest, `observer_arm`, report to observed/coordinator, no chaining | keep |
| coordinator mode | `/coordinator on/off/status`, `KARYA_COORDINATOR_MODE=1`, `KARYA_COORDINATOR_EXTRA_TOOLS`; coordinator prompt replaces main prompt; toolkit narrowed to thread tools + `task_stop` extras; worker threads keep full tools; snapshot restores mode | keep |
| workflow | host cookbook recipe over spawn/send/read (`docs/cookbook/multiagent-workflows.md`); not a Karya subsystem | keep as host recipe |
| worktree isolation | `thread_spawn isolation=worktree` via `core/worktree` | keep |
| limits | `ThreadLimits` live concurrency/depth caps + `ThreadBudget` wall-time/limit stops with loud `limit_hit` | keep |

## What not to copy

- Verbatim prompts or vendor names in product surfaces.
- A second scheduler or a graph/workflow engine inside Karya.
- A cross-session mailbox: Karya already has Klark/A2A for peers.
- Automatic approval relay through an agent message.
