# 013 — Builtin Plugin Registry

## Scope

Introduce a Go-native extension registry for builtin bundles so Karya stops hard-coding tools and other bundled capabilities as scattered slices.

This is a registry spike, not a marketplace, installer, updater, or Go `plugin` runtime.

## Current Go State

- `lib/tools/builtin/builtin.go` returns one hard-coded definition list.
- `lib/tools/registry.go` only knows about tool definitions passed at construction time.
- `lib/skills/skills.go` can load filesystem, bundled, and MCP skills, but there is no shared extension registry concept.
- There is no `lib/plugins` package and no structured builtin bundle metadata.

## Reference Path

- `../references/cli-agent/src/utils/plugins/pluginLoader.ts`
- `../references/cli-agent/src/utils/plugins/loadPluginCommands.ts`
- `../references/cli-agent/src/utils/plugins/loadPluginAgents.ts`
- `../references/cli-agent/src/tools/AgentTool/loadAgentsDir.ts`

## Packages And Files

Existing files to change:

- `lib/tools/builtin/builtin.go`
- `lib/tools/registry.go`
- `lib/skills/skills.go`
- `lib/cli/root.go`

New files likely needed:

- `lib/plugins/registry.go`
- `lib/plugins/plugin.go`
- `lib/plugins/bundled/*`

## Acceptance Criteria

- Karya defines one registry type for bundled extension packs with stable ID, version, source kind, and component lists.
- Builtin tools migrate onto that registry instead of being the only hard-coded slice in the binary.
- The registry can carry at least tools, skills, prompts, and MCP config seeds; command or agent hooks may be reserved but do not need full parity in this spike.
- Registry loading is deterministic and produces warnings, not startup panics, for bad builtin bundle metadata.
- Filesystem skill discovery from spec 006 keeps working; the registry layers under it rather than replacing it.
- Do not use the Go standard-library `plugin` package; the release matrix in spec 008 needs a portable solution.
- Do not build marketplace install/update UX in this spike.

## Tests

- duplicate bundle detection
- stable iteration order
- builtin tool migration coverage proving current builtin tools still register
- warning behavior for invalid bundle metadata
- component filtering by kind and source

## Sequencing Notes

- Land after spec 011 if builtin bundles are allowed to contribute MCP prompts or resources.
- Keep the initial registry narrow and internal; external plugin discovery can layer on later.
- Remote/cloud work in spec 014 may reuse registry metadata, but should not block this migration.
