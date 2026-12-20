# Spec: LSP Integration

Status: draft · Owner: core/server · Reference design: leading CLI agent runtime (RE-derived)
Scope (Muthu): support **Go (ours)** first, plus a **custom server declaration mechanism**
(plugins/config) for any language.

## Tool: `lsp`
- Operations: `go_to_definition, find_references, hover, document_symbol, workspace_symbol,
  go_to_implementation, prepare_call_hierarchy, incoming_calls, outgoing_calls`.
- Params: `{operation, file_path, line (1-based), character (1-based), query?}`.
- Output: `{operation, result, file_path, result_count?, file_count?}`; `max_result_size_chars:
  100_000`; read-only; deferrable.
- Mapping to LSP requests: `textDocument/definition`, `textDocument/references
  (includeDeclaration)`, `textDocument/hover`, `textDocument/documentSymbol`,
  `workspace/symbol {query}`, `textDocument/implementation`; call-hierarchy ops first prepare
  then incoming/outgoing. Convert positions to 0-based. Filter results of git-ignored paths
  (`git check-ignore` in batches of 50); format with counts.

## Server configuration
- **Built-in (ours)**: Go ships as a known server (`gopls` command, `go` extension map) —
  detected from PATH at startup; missing binary → clear "server not available" error.
- **Custom**: server entries declared in config/plugins: `{name, command, args?, env?,
  extension_to_language: {".ts":"typescript", …}, settings?, startup_timeout?, request_timeout?,
  max_restarts?, diagnostics?: bool}`. `${var}` substitution into commands. First server
  registered for an extension wins (later ones warn "already handled by …").
- Validation: command required, non-empty extension map; invalid entries → `lsp_config_invalid`.

## Lifecycle
- Lazy start on first file of a handled extension; states stopped/starting/running/error.
- Spawn with env/cwd = project dir; answer `workspace/configuration` from `settings` dotted
  sections; ignore `client/registerCapability`.
- `initialize`: clientInfo, workspaceFolders/rootUri, capabilities (publishDiagnostics with
  relatedInformation + tag support, hover markdown, definition linkSupport, hierarchical symbols,
  callHierarchy, utf-16 positions).
- Crash handling: restart up to `max_restarts` (default 3) then declare failed; errno-specific
  start-failure messages (ENOENT/EACCES…).
- Requests: per-server timeout default 60s; **3 retries on `ContentModified` (-32801)** with
  500ms ×2ⁿ backoff; notifications guarded by health.

## Document sync & Edit/Write integration
- Open-docs map (LRU, max 50): `didOpen {languageId, version, text}`, full-text `didChange`,
  `didSave`.
- **After every successful edit/write**: clear prior diagnostics for the file, then
  `changeFile` + `saveFile` so the server republishes fresh diagnostics.

## Diagnostics surfacing
- Register `textDocument/publishDiagnostics` per server (unless `diagnostics:false`).
- Drop stale diagnostics (server version < current doc version); map severity 1–4 →
  Error/Warning/Info/Hint; skip empty sets; register pending per session.
- Delivery is **attachment-based**, not tool-based: pending sets drain into
  `{type:"diagnostics", files:[…]}` context attachments injected next turn. Also accept external
  diagnostics (IDE/MCP) with baseline/before-edit semantics.
- No completion/editor features: hover/definition/references/symbols via the tool only.

## Acceptance
- gopls: definition/references/hover/symbols/diagnostics end-to-end on a small Go module.
- Edit → didChange/didSave → fresh diagnostics attachment next turn.
- ContentModified retry; restart cap; custom server declaration from config validated.

## Implementation (Karya, issue #10)
- `core/lsp`: JSON-RPC over stdio with Content-Length framing (`jsonrpc.go`), per-server
  lifecycle (`server.go`), routing + diagnostics store (`manager.go`), operations and formatting
  (`ops.go`), config (`config.go`). `core/lsp/lsptest` is the fake server the tests run.
- Config: `"lsp": {"<name>": {...}}` in `~/.karya/karya.json` only (fields above; timeouts in ms).
  A folder `.karya/karya.json` may only set `{"disabled": true}` on a server: command, args, env
  and settings can all run programs, and a cloned repo must not. `${root}`, `${workspaceFolder}`,
  `${home}` and `${env:NAME}` are filled into command/args/env. User declarations come before the
  built-in gopls, so a user server for `.go` wins. A machine entry named `gopls` without a command
  refines the built-in (settings, timeouts).
- gopls: found on PATH, `$GOBIN`, `$GOPATH/bin` or `~/go/bin`; not shipped.
- Tool `lsp` (`core/server/lsp.go`): read-only, deferred (`deferredTools` in engine.go), paths
  outside the folder refused. `KARYA_LSP=off` removes it.
- Diagnostics: until toolnexus has an attachment hook
  (`docs/toolnexus-requests/diagnostics-attachments.md`) they are appended to the edit's tool
  result when the server is warm (wait `KARYA_LSP_DIAG_WAIT_MS`, default 1500), else to the
  session's next tool result.
- Not done yet: external (IDE/MCP) diagnostics with baseline semantics; plugin declarations (Karya
  has no plugin system yet); diagnostics for ACP/exec providers and inside sub-agents (their tools
  bypass the parent's AfterTool; the lsp tool re-syncs from disk before each request instead);
  diagnostics for files the session did not edit (e.g. a caller broken by the change).
