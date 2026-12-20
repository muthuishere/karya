# Spec: Agent Memory (auto-memory)

Status: draft · Owner: core/server · Reference design: leading CLI agent runtime (RE-derived)
Karya already has `core/server/crossmem.go` (cross-session memory); this spec defines the
document-store auto-memory layer on top.

## Storage
- Per-scope directories keyed by sanitized project slug:
  - project: `~/.karya/agent-memory/<slug>/`
  - local: `~/.karya/agent-memory-local/<slug>/`
  - user: `~/.karya/agent-memory/<user-scope>/`
  - team/shared memory mounts: read-write or read-only ("public project memory").
- Index file: `MEMORY.md` at the directory root. Caps: 200 lines / 25 000 bytes (server rejects
  oversized with `index_too_large`, secrets with `content_secret`, oversized paths).
- Entry format: each memory is its own markdown file **with frontmatter**; the index holds only
  one-line pointers: `- [Title](file.md) — one-line hook` (~150 chars). "Never write memory
  content directly into the index." Recall exposes only the first 4096 bytes / 200 lines of a file;
  continuation files (`-2.md`) are linted against.

## Writes
- The model writes memories via dedicated tools: `memory_read` (store + path; outcome
  ok/not_found/refused; store_kind personal|project; version + updatedAt) and a write/update tool.
- The system prompt's memory section instructs: "For each thing worth remembering, write or
  update a memory file at the top level of the memory directory… the auto-memory section of your
  system prompt is the source of truth."
- **Background consolidation pass ("dream")**: an idle-time job reorganizes a memory directory —
  dedupe, merge, rewrite the index, archive stale entries. (This is the "dream" capability
  Muthu asked about: it exists in the reference design as memory consolidation.)
- Lifecycle events `memory_paused / memory_resumed / auto_memory_off / auto_memory_back_on`
  trigger context re-injection. Read-only gating when trust/write grants are absent.

## Surfacing
- The memory index is injected into context at session start and after lifecycle events.
- Recalled entries ride `relevant_memories` attachments; index entries may render
  "(could not be fetched — call <read tool> when you need it)".
- UI: "open auto-memory folder" affordance.

## Machine settings edit
- Hidden `karya edit-memory-settings --json` subcommand (invoked by IDE hosts, not by hand):
  reads one JSON settings edit from stdin (4096-byte read), rejects TTY stdin, writes, prints
  `{ok:true, written:…}`.

## Acceptance
- Write memory → file + index pointer; index cap enforcement; read-back within byte/line caps.
- Consolidation pass runs on idle and produces a reorganized directory + valid index.
- Lifecycle pause/resume re-injects context; read-only gating honored.

## Karya implementation (issue #11)
- Code: `core/memory` (storage, caps, secret refusal, settings, dream plan apply; no engine
  import), `core/server/memory.go` (tools, prompt section, lifecycle notes),
  `core/server/dream.go` (consolidation pass, idle trigger), `core/server/memquery.go`
  (`/memory`, `/dream`), `core/cli/memsettings` (hidden `karya edit-memory-settings --json`).
- Paths follow this spec, not 006's `~/.karya/projects/<path>/memory/`: project
  `~/.karya/agent-memory/<slug>/`, local `~/.karya/agent-memory-local/<slug>/`, user
  `~/.karya/agent-memory/@user/` (`<slug>` = path tail + 8 hex of its hash). Team stores are
  `mounts` in `~/.karya/memory.json` only.
- Settings: `~/.karya/memory.json` merged with `<folder>/.karya/memory.json`; the folder file
  can only turn things off or down (no idle dream, dream model or mounts from a cloned repo).
- Injection: `(*Toolnexus).memorySection(p)` is appended to the system prompt when a session's
  prompt is pinned (session start). Later changes (pause/resume, off/on, a dream pass) reach a
  live session as a `<karya-memory>` note in front of its next user message, so the cached
  prefix never changes. ACP/exec agents get no memory section.
- Relation to crossmem: crossmem = what other agents recently did here (volatile, read-only);
  auto-memory = what Karya chose to keep (durable). Separate sections; neither feeds the other.
- Dream trigger: `dream: manual` by default (only `/dream`, one model call); `idle` is opt-in in
  the machine file (after `dreamIdleMinutes`, default 15, with at least `dreamMinWrites`,
  default 5, writes since the last pass; at most one automatic try per 6 h); `off` refuses.
  The model returns a JSON plan; Go validates it whole, archives old versions to
  `archive/dream-<stamp>/`, writes files and rebuilds MEMORY.md.
- Permissions: `memory_read` is read-only (sub-agents get it); `memory_write` (save/update/
  forget) asks in default mode and is not given to sub-agents.
