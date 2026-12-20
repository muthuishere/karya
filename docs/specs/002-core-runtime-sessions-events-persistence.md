# 002 — Core Runtime, Sessions, Events, And Persistence

## Scope

Implement the headless runtime spine: session engine, agent loop seam, event stream, JSONL transcript storage, and fake-provider execution path.

## Packages

- `lib/events`
- `lib/persistence`
- `lib/persistence/jsonl`
- `lib/session`
- `lib/agentloop`
- `lib/ui`
- `lib/model`

## Extractable Contracts

`lib/events` and `lib/persistence/jsonl` should be reusable outside Karya.

Rules:

- `lib/events` defines data types only; no filesystem, CLI, model, or tool imports.
- `lib/persistence/jsonl` depends on `lib/events` and stdlib only.
- `lib/session` composes these packages but must not leak internal transcript paths into model/tool packages.

## Event Envelope

```go
type Event struct {
    Type      string         `json:"type"`
    SessionID string         `json:"session_id,omitempty"`
    TurnID    string         `json:"turn_id,omitempty"`
    ToolID    string         `json:"tool_id,omitempty"`
    Time      time.Time      `json:"time"`
    Data      map[string]any `json:"data,omitempty"`
}
```

Initial events:

- `session_start`
- `user_message`
- `assistant_delta`
- `assistant_message`
- `tool_start`
- `tool_progress`
- `tool_result`
- `tool_error`
- `permission_request`
- `permission_result`
- `session_end`
- `error`

## Persistence Layout

```text
~/.karya/projects/<encoded-project-path>/
├── sessions/<session-id>.jsonl
├── sidechains/
├── artifacts/
└── memory/MEMORY.md
```

## Acceptance Criteria

- `karya --print "hello"` can run against a fake provider in tests.
- Stream JSON emits one JSON object per line.
- Transcript append/read/list works across process boundaries.
- Session files are append-only JSONL.
- Session directories use private permissions where supported.
- Corrupt transcript rows produce actionable errors.

## Tests

- event JSON encoding
- stream JSON line encoding
- transcript append/read/list
- missing session
- corrupt JSONL row
- context cancellation
- fake provider turn lifecycle
- output format validation
