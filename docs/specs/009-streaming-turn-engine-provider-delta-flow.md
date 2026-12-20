# 009 — Streaming Turn Engine And Provider Delta Flow

## Scope

Implement the local streaming turn path that the TRD already calls for, so Karya can render live assistant output, record deltas durably, and hand complete tool-use blocks to execution.

This is a parity spike, not a full port of the reference retry, compaction, or cloud stack.

## Current Go State

- `lib/model/model.go` exposes only `Provider.Send(...)`.
- `lib/agentloop/runner.go` buffers the whole assistant response before writing one `assistant_message` event.
- `lib/providers/anthropic/provider.go` can set `Stream: true`, but the runtime does not consume provider deltas.
- `karya --output-format stream-json` currently replays buffered events after the turn finishes.

## Reference Path

- `../references/cli-agent/src/QueryEngine.ts`
- `../references/cli-agent/src/query.ts`
- the reference runtime's API client module

## Packages And Files

Existing files to change:

- `lib/model/model.go`
- `lib/agentloop/runner.go`
- `lib/providers/anthropic/provider.go`
- `lib/events/events.go`
- `lib/session/runtime.go`
- `lib/cli/root.go`

New files likely needed:

- `lib/model/stream.go`
- `lib/agentloop/turn_stream.go`
- `lib/providers/anthropic/stream.go`

## Acceptance Criteria

- `lib/model` exposes a streamed turn contract alongside final response types.
- Anthropic streaming frames are parsed into typed Go events without leaking provider-specific wire types into `lib/agentloop`.
- The agent loop emits `assistant_delta` events as text and tool-use input arrives, then emits one final `assistant_message` when the turn is complete.
- Tool execution starts only after streamed tool-use blocks are structurally complete and validated.
- `--output-format stream-json` becomes a live event stream instead of post-run replay.
- Text and JSON output modes still return the same final answer semantics as today.
- Cancellation closes the stream, records a terminal event, and does not leave transcripts in an ambiguous state.
- Do not pull reactive compaction, budget recovery, or provider-specific auth complexity into this spike.

## Tests

- fake streaming provider with interleaved text and tool-use deltas
- Anthropic stream fixtures for text delta, tool-use delta, stop, and error frames
- `stream-json` CLI output arrives before full completion
- cancellation mid-stream writes terminal transcript state
- sync compatibility coverage for existing non-streaming tests

## Sequencing Notes

- Land before spec 010 and spec 014.
- Reuse the JSONL transcript format from spec 002 instead of inventing a second event store.
- Change provider/model contracts first, then agent loop assembly, then CLI output plumbing.
