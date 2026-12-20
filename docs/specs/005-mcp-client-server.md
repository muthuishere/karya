# 005 — MCP Client And Server

## Scope

Implement MCP config, stdio client, tool/resource adapters, and Karya MCP server mode.

## Packages

- `lib/mcp`
- `lib/mcp/protocol`
- `lib/mcp/client`
- `lib/mcp/server`

## Extractable Contracts

`lib/mcp/protocol` should stay extractable:

- MCP config structs
- JSON-RPC request/response envelopes
- server state types
- name normalization

It must not depend on Karya tools, sessions, CLI, or UI.

`lib/mcp/client` adapts protocol clients into Karya tool interfaces and can remain Karya-specific.

## Config Roots

- `<repo>/.mcp.json`
- `~/.karya/config.json`
- `<repo>/.karya/config.json`
- `<repo>/.karya/config.local.json`

## Supported V1 Config

```json
{
  "mcpServers": {
    "name": {
      "type": "stdio",
      "command": "server-command",
      "args": [],
      "env": {}
    }
  }
}
```

## Responsibilities

Client:

- connect to stdio MCP servers
- list tools/resources/prompts
- normalize tool names as `mcp__server__tool`
- adapt MCP tools into `lib/tools.Tool`
- surface failed/auth-needed/pending/disabled states

Server:

- `karya mcp serve`
- expose local Karya tools over stdio
- implement `tools/list`
- implement `tools/call`

## Acceptance Criteria

- fake stdio MCP server connects in tests
- MCP tools appear in internal tool registry
- MCP calls use same permission/execution path as built-ins
- `karya mcp serve` exposes read-only local tools
- failures return MCP-compliant error results

## Tests

- config parsing
- name normalization
- stdio handshake
- list tools adaptation
- call tool timeout/cancellation
- server `tools/list`
- server `tools/call`
