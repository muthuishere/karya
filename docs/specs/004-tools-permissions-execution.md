# 004 — Tools, Permissions, And Execution

## Scope

Implement tool contracts, registry, permission policy, read-only built-ins, execution orchestration, and large-output handling.

## Packages

- `lib/tools`
- `lib/tools/schema`
- `lib/tools/builtin`
- `lib/permissions`
- `lib/toolexec`

## Extractable Contracts

`lib/tools/schema` should be extractable as a generic agent-tool schema/registry library.

Rules:

- schema package defines `Tool`, metadata, registry, and JSON schema helpers only.
- no imports from session, agentloop, CLI, UI, or provider packages.
- `lib/toolexec` owns execution policy and may depend on permissions/events.

## Initial Built-In Tools

- `file_read`
- `file_write`
- `file_edit`
- `glob`
- `grep`
- `bash`
- `todo_write`
- `ask_user`
- `skill`
- `agent`
- `mcp_call`
- `mcp_list_resources`
- `mcp_read_resource`

Implement read-only tools first:

- `file_read`
- `glob`
- `grep`

## Permission Modes

- `default`
- `plan`
- `accept-edits`
- `bypass-dangerously`

## Execution Rules

- read-only tools may run concurrently
- mutating tools run serially
- destructive shell commands require explicit approval
- outputs are truncated or stored as artifacts centrally
- tool calls are persisted as events

## Acceptance Criteria

- registry rejects duplicate tool names
- read-only built-ins work inside allowed roots
- writes outside allowed roots are rejected
- shell defaults to permission-required
- tool execution emits start/progress/result/error events
- large output policy is tested

## Tests

- registry lookup/dedupe
- metadata preservation
- JSON schema validation path
- path normalization
- deny outside root
- concurrent read-only execution
- serial mutating placeholder behavior
- output truncation/artifact handoff
