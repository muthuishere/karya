# Toolnexus request: context attachments after a tool (Go first)

From Karya, against `github.com/muthuishere/toolnexus/golang` v0.28.0. Needed by the LSP integration (`docs/specs/lsp-integration.md`, issue #10).

## What Karya needs

After an edit/write/apply_patch, the language server republishes diagnostics a few hundred milliseconds later. The spec delivers them as a **context attachment** (`{type: "diagnostics", files: [...]}`) that the engine adds to the next model request, separate from the tool result: the edit's own result stays the diff, and the attachment can arrive after the tool returned.

Toolnexus has no such channel today. The hooks available are:
- `AfterTool`: can only rewrite the result of the call that just ran.
- `AfterRound`: can inject plain user messages, but only as whole user turns, and a final-round injection forces another model call.
- `BeforeLLM`: can rewrite messages, but the change is not stored, so the transcript and the prompt cache drift.

## Request

`Hooks.Attachments func(ctx context.Context, ev AttachmentsEvent) ([]Attachment, error)`, called just before each model request (after `BeforeLLM` would see the messages), where:

```go
type Attachment struct {
    Type string // "diagnostics", "file_changed", ... (host-defined)
    Text string // what the model reads
}
type AttachmentsEvent struct {
    Turn     int
    Messages []any // read-only
}
```

The engine appends the returned attachments to the last user/tool message of the request as extra text content (a `<type>` block per attachment), **stores them in the transcript** like any other content (so resuming and the cache prefix match), and fires the hook again on the next request so late arrivals are picked up without forcing a model call.

## Karya's workaround meanwhile

`core/server/lsp.go` `lspAfterTool`: after an edit, Karya syncs the file to the running server, waits up to `KARYA_LSP_DIAG_WAIT_MS` (default 1500) for the fresh set, and appends a `<diagnostics>` block to that tool's result. Sets that arrive later (a cold server, slow type-checking) are appended to the session's next tool result. Once the hook exists, `lspAfterTool` stops appending and `Attachments` drains `Manager.Drain(session)` instead; diagnostics left at the end of a turn then reach the next turn's first request even when it calls no tool.
