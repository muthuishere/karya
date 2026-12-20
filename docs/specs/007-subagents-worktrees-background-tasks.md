# 007 — Subagents, Worktrees, And Background Tasks

## Scope

Implement subagent execution after headless runtime, tools, permissions, and persistence are stable.

## Packages

- `lib/subagents`
- `lib/tasks`
- `lib/worktree`
- `lib/session`

## Extractable Contracts

`lib/tasks` should define generic task lifecycle types without importing model providers or UI.

`lib/worktree` should wrap git worktree operations behind a narrow interface so it can be replaced or tested with fakes.

## Subagent Modes

Phase 1:

- synchronous subagent execution
- same repository and cwd unless overridden
- sidechain transcript

Phase 2:

- background subagents
- task list/output/stop commands
- worktree isolation

## Task States

- `pending`
- `running`
- `completed`
- `failed`
- `cancelled`

## Acceptance Criteria

- parent agent can spawn a bounded subagent
- subagent has explicit cwd and permission mode
- subagent transcript is written as sidechain
- parent receives concise result summary
- background task state can be listed
- worktree operations never run on dirty state without explicit policy

## Tests

- synchronous subagent with fake provider
- sidechain transcript creation
- permission mode propagation
- task state transitions
- cancellation
- fake worktree lifecycle
