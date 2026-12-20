# 011 — MCP HTTP Transport And Resource Prompt Parity

## Scope

Finish the MCP parity path that is only partially wired today: stable stdio plus HTTP transport, and runtime exposure for resources and prompts in addition to tools.

This spike explicitly excludes OAuth, SSE, WebSocket, IDE-only transports, and hosted connector flows.

## Current Go State

- `lib/mcp/protocol/protocol.go` already models `stdio`, `http`, and `streamable-http`.
- `lib/mcp/client/http_client.go` already preserves `Mcp-Session-Id` across requests.
- `lib/tools/builtin/mcp.go` exposes tool call and resource read surfaces, but not prompt parity.
- `lib/cli/mcp_command.go` only provides a minimal config UX and `karya mcp serve` only registers two read-only tools.

## Reference Path

- `../references/cli-agent/src/services/mcp/types.ts`
- `../references/cli-agent/src/services/mcp/config.ts`
- `../references/cli-agent/src/services/mcp/client.ts`
- `../references/cli-agent/src/entrypoints/mcp.ts`

## Packages And Files

Existing files to change:

- `lib/mcp/protocol/protocol.go`
- `lib/mcp/client/client.go`
- `lib/mcp/client/http_client.go`
- `lib/mcp/broker.go`
- `lib/tools/builtin/mcp.go`
- `lib/cli/mcp_command.go`
- `lib/mcp/server/server.go`

New files likely needed:

- `lib/tools/builtin/mcp_prompt.go`
- `lib/mcp/discovery.go`

## Acceptance Criteria

- Layered MCP config supports both stdio and HTTP entries, including URL and optional headers for HTTP transports.
- `mcp add` can write either a stdio server or an HTTP server entry without breaking existing config format.
- The shared MCP client interface supports initialize, tools, resources, prompts, and session-header continuity for both stdio and HTTP.
- Runtime parity includes prompts: MCP prompts can be listed/read through Go runtime surfaces and fed into the skills/instructions path where needed.
- `karya mcp serve` can register local resources and prompts in the same registry that already serves tools.
- CLI output for `mcp list` distinguishes transport, source path, and clear failure state.
- Prompt/resource support uses the same normalization and permission expectations as the existing tool path.

## Tests

- stdio plus HTTP config parsing
- fake HTTP MCP server handshake with session header reuse
- prompt list/get and resource list/read across both transports
- server-side tests for `resources/list`, `resources/read`, `prompts/list`, and `prompts/get`
- `mcp add --type http` file-write coverage

## Sequencing Notes

- This completes the unfinished edges of spec 005 rather than replacing it.
- Land before spec 013 so registry work can depend on stable MCP prompt/resource surfaces.
- Remote/cloud work in spec 014 can reuse transport conventions but must not depend on MCP auth features.
