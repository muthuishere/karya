# 006 — Skills, Instructions, And Memory

## Scope

Implement skill parsing/discovery, instruction discovery for both `AGENTS.md` and vendor-named instruction files, and durable memory loading.

## Packages

- `lib/skills`
- `lib/skills/parser`
- `lib/instructions`
- `lib/memory`

## Extractable Contracts

This area should be designed for future extraction.

Extractable candidates:

- `lib/skills/parser`: parse `SKILL.md` frontmatter and body.
- `lib/skills/discovery`: discover skill roots and dedupe by canonical path/name.
- `lib/instructions`: discover and order `AGENTS.md` and vendor-named instruction files.

Extraction rules:

- parser/discovery packages must not import Karya session, model, CLI, UI, MCP client, or tool execution packages.
- Karya-specific skill invocation lives outside the parser, in an adapter that converts parsed skills into tools/commands.
- MCP-sourced skills are parsed through the same parser but executed through stricter Karya runtime policy.

## Skill Roots

- `~/.agents/skills`
- vendor-named user skill folders
- `<repo>/.agents/skills`
- vendor-named repo skill folders
- embedded bundled skills
- MCP-provided prompts/skills

## Skill Frontmatter

- `name`
- `description`
- `when_to_use`
- `allowed-tools`
- `argument-hint`
- `arguments`
- `model`
- `effort`
- `disable-model-invocation`
- `user-invocable`
- `context`
- `agent`

## Skill Rules

- project-local skills override global skills
- `.agents/skills` and vendor-named skill folders are both first-class
- load failures warn but do not block startup
- duplicate skills dedupe predictably
- MCP-sourced skills cannot execute local shell frontmatter

## Instruction Roots

- the vendor-named user instruction file
- `~/.agents/AGENTS.md`
- project and nested vendor-named instruction files
- project and nested `AGENTS.md`
- MCP-provided instructions/prompts/skills
- explicit CLI system prompt flags

## Instruction Rules

- read both `AGENTS.md` and vendor-named instruction files when both exist
- neither file replaces the other
- load global files first
- load project/nested files from repo root to cwd
- attach MCP instructions after local files
- explicit CLI prompts apply last
- debug output lists sources without dumping content

## Memory

Initial memory path:

```text
~/.karya/projects/<encoded-project-path>/memory/MEMORY.md
```

MVP:

- locate memory directory
- read `MEMORY.md`
- inject memory when enabled
- command support to show memory path

## Acceptance Criteria

- skills load from all four standard local/global roots
- project skill overrides global skill with same name
- MCP skill parsing uses same parser with stricter execution policy
- both `AGENTS.md` and vendor-named instruction files load in correct order
- memory missing file is non-fatal
- memory can be disabled

## Tests

- frontmatter parsing
- invalid frontmatter warning
- canonical path dedupe
- project-over-global override
- MCP skill safety restrictions
- same-directory `AGENTS.md` plus vendor-named instruction files
- nested instruction ordering
- memory path encoding
- missing memory behavior
