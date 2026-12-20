# 014 — Deferred: Remote Cloud Session Parity Spike

> **Current status:** deferred and out of scope unless explicitly requested later.

## Scope

Create the local architecture seam for remote or cloud-backed sessions so Karya can attach to streamed remote work later without rewriting sessions, tasks, or UI.

This spike is transport and adapter work only. It does not include production auth, provisioning, or marketplace/cloud product flows.

This document is kept as a deferred future spike. It is **not** part of the current implementation target.

## Current Go State

- Session storage is local JSONL only in `lib/session` and `lib/persistence/jsonl`.
- `lib/events/events.go` is local-runtime focused and not yet paired with a remote session adapter.
- `lib/tasks/tasks.go` is process-local and disappears when the process exits.
- There is no `lib/remote` package, remote permission bridge, or remote transcript mirror path.

## Reference Path

- `../references/cli-agent/src/remote/RemoteSessionManager.ts`
- `../references/cli-agent/src/remote/SessionsWebSocket.ts`
- `../references/cli-agent/src/remote/sdkMessageAdapter.ts`

## Packages And Files

Existing files to change:

- `lib/session/runtime.go`
- `lib/events/events.go`
- `lib/tasks/tasks.go`
- `lib/cli/session_command.go`
- `lib/permissions/policy.go`

New files likely needed:

- `lib/remote/client.go`
- `lib/remote/wsclient.go`
- `lib/remote/adapter.go`
- `lib/remote/cache.go`
- `lib/session/remote.go`

## Acceptance Criteria

- Karya defines a transport-neutral remote session client interface for connect, send prompt, receive event stream, answer permission requests, cancel, and close.
- Remote frames are adapted into the same local event and task surfaces consumed by transcripts, CLI commands, and TUI code.
- Remote events can be mirrored into local JSONL transcripts so `session list/show` still works after reconnect or detach.
- Remote sessions reuse the shared background task states and notification model from spec 012.
- Permission requests from remote sessions map onto the same approval/result model used locally, even if the first implementation is test-only.
- The initial spike uses fake HTTP/WebSocket transports in tests and explicitly skips OAuth, org selection, production endpoints, and cloud scheduler logic.
- Local execution remains the default and remote mode is explicit.

## Tests

- adapter coverage for remote assistant delta, tool progress, and terminal result frames
- permission request/response round trip over fake remote transport
- reconnect and transcript mirror coverage without duplicate event replay
- remote session lifecycle mapping onto shared task states

## Sequencing Notes

- Depends on spec 009 for streamed event shape and spec 012 for shared task lifecycle.
- Reuse the same transcript, session summary, and TUI consumers from earlier specs instead of building a second presentation path.
- Do not expose a production cloud command surface until fake-transport attach/resume tests are stable.
