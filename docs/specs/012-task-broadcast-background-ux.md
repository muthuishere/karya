# 012 — Task Broadcast And Background UX

## Scope

Make background work visible without poll-only UX by adding task lifecycle broadcast, durable notifications, and a first-class way to inspect background results inside one local Karya process.

This spike stays local-process only. Cross-process attach or daemon behavior belongs to the remote/cloud work.

## Current Go State

- `lib/subagents/subagents.go` can already start background work against `tasks.Store`.
- `lib/tasks/tasks.go` is an in-memory store with no subscription or broadcast API.
- `lib/cli/task_command.go` supports list/show/cancel only.
- `lib/tools/builtin/agent.go` returns start metadata, but completion is only discoverable by manual polling.
- The most useful durable artifact today is the child transcript path carried in task metadata.

## Reference Path

- `../references/cli-agent/src/Task.ts`
- `../references/cli-agent/src/tools/TaskOutputTool/TaskOutputTool.tsx`
- `../references/cli-agent/src/components/TaskListV2.tsx`
- `../references/cli-agent/src/components/SessionBackgroundHint.tsx`
- `../references/cli-agent/src/tools/AgentTool/AgentTool.tsx`

## Packages And Files

Existing files to change:

- `lib/tasks/tasks.go`
- `lib/subagents/subagents.go`
- `lib/cli/task_command.go`
- `lib/cli/run_helpers.go`
- `lib/tools/builtin/agent.go`
- `lib/session/runtime.go`

New files likely needed:

- `lib/tasks/broadcast.go`
- `lib/tasks/output.go`
- `lib/cli/task_output_command.go`

## Acceptance Criteria

- Task state changes publish ordered lifecycle notifications to in-process subscribers.
- Parent session transcripts receive durable task notification events for terminal background state changes.
- Interactive UX surfaces completion/failure notifications without requiring `/task list`.
- `karya task show` and JSON output include transcript path, output path when available, timestamps, and terminal summary.
- Add a dedicated `task output` command only if path disclosure is insufficient for scripts and TUI integration.
- Background subagents and future background shell/remote tasks share one task model and one notification path.
- Bare mode may disable automatic background suggestions, but manual task inspection still works.

## Tests

- subscriber ordering for create/start/complete
- cancellation broadcast and runner stop behavior
- transcript notification append on terminal state changes
- CLI text and JSON output coverage for task metadata
- interactive notification coverage with fake task completion

## Sequencing Notes

- Builds on spec 007 and should consume the streamed runtime from spec 009.
- Bubble Tea UI from spec 010 should listen to the broadcast API, not special-case store internals.
- Spec 014 should map remote tasks onto the same states and notification model.
