# Spec: Prompt Architecture (system prompt composition)

Status: draft · Owner: core · Reference design: leading CLI agent runtime (RE-derived, see `docs/specs/README.md` provenance note)

## Goal
Replace the single static system prompt with a **named-section composer**: ordered sections,
each built by its own function, joined into the final prompt. Enables per-mode prompts,
prompt caching, snapshot replay, and moving machine-specific context into the first user message.

## Design

### 1. Section model
- A section is `{id, heading, body, scope: "static" | "session"}`.
- Static lead sections (fixed order): `intro` (identity + "never guess URLs" rule), `system`
  (permission-mode note, prompt-injection note), `doing_tasks` (engineering-task guidance, code
  conventions: no unrequested features/refactors, minimal comments), `actions` (reversibility and
  git-safety rules), `tools` (prefer dedicated tools over shell, parallel calls), `tone`
  (concise, `file:line` references, no emoji unless asked).
- Session-scoped sections decided at runtime by booleans/flags: `communication`, `memory`,
  `surface` (terminal/desktop/web variants), `env_info_static` (model IDs, CLI availability),
  `bg_session`, `context_management`, `session_guidance` (fork/subagent guidance),
  `overcorrection`, `finishing_work`, `autonomy_append`.
- Heading normalization table maps internal ids to display headings.
- **Bare mode**: prompt collapses to `CWD: …\nDate: …` only.

### 2. Dynamic machine context
- Collected per session: `{working_directory, is_worktree, is_git_repo, additional_dirs, platform,
  shell, os_version, scratchpad_dir, cli_tools}` rendered under `# Environment` /
  "You have been invoked in the following environment:".
- Incremental updates emit an `# Environment update` event with the field diff.
- **`--exclude-dynamic-sections` (prompt-cache mode)**: when set, dynamic section bodies are split
  into a `{heading: body}` map and rendered into the **first user message** (userContext); the
  system prompt keeps only static content. Requires each dynamic section to start with
  `# <heading>` (validated).

### 3. User overrides
- Flags: `--system-prompt[=text|file]`, `--append-system-prompt[=text|file]` (mutually exclusive
  flag/file pairs), `--append-subagent-system-prompt[-file]` (gated behind an env opt-in).
- A custom system prompt **replaces** the default; append fragments are inserted at a
  `__SYSTEM_PROMPT_DYNAMIC_BOUNDARY__` marker: shared fragments before it, session fragments after.

### 4. Prompt snapshots
- Every turn records a `prompt_snapshot` attachment: rendered system prompt blocks + tool
  descriptors + hash (`source: live_recorded`).
- Later turns/resumes replay the identical prompt from the snapshot (`source: from_snapshot`)
  so provider prefix caches stay byte-stable. Live/recorded diffs are classified and logged.
- Boolean flag `--system-prompt-snapshot` opts in; subagents may be force-enabled via env.

### 5. `<system-reminder>` channel
- Harness→model injections (file changes, todos, task status, memory staleness, hook context) are
  rendered into user messages flagged meta and wrapped in `<system-reminder>…</system-reminder>`.
- Tag-forgery defense: detect lookalike/homoglyph tag names; envelopes carry a framing signature.
- Mid-conversation system turns are separate `{role:"system"}` records, not reminders.

### 6. Tool descriptions
- Each tool exposes an async `prompt()` returning its description; rendered into the request's
  tool list. Deferred tools ship names-only with `defer_loading: true`.
- Token accounting treats tools as categories: system prompt / system tools / MCP tools /
  custom agents / memory / skills.

### 7. Prompt-cache breakpoints (Anthropic)
- `cache_control {type:"ephemeral", ttl?, scope?}` helpers.
- System prompt blocks partitioned around the boundary marker: pre-boundary static → `scope:"global"`;
  post-boundary → `"org"`. First user message env block and `<user_rules>` block carry breakpoints;
  transcript tail block carries one. Audit hashes track prefix coverage per region.

## Acceptance
- Prompt built from ≥6 static + ≥8 session sections; bare mode emits only CWD/Date.
- `--exclude-dynamic-sections` verified to move env/git sections into turn-1 user message.
- Snapshot replay byte-identical across resume (hash test).
- Cache breakpoint placement unit-tested against the provider wire format.

## Implementation status (Karya, issue #5)
- Composer: `core/sysprompt` (sections, headings, bare mode, registry, reminders). Static sections live in
  `core/loader/prompt.go`; session sections are composed per session in `core/server/sysprompt.go`.
- The boundary is structural (`sessPrompt.Static`, a byte offset), not a marker string, so no marker can
  leak to the wire or the stored history.
- Switches are env vars, because clients spawn karyad with a fixed argv: `KARYA_BARE_PROMPT=1`,
  `KARYA_EXCLUDE_DYNAMIC_SECTIONS=1`, `KARYA_SYSTEM_PROMPT[_FILE]`, `KARYA_APPEND_SYSTEM_PROMPT[_FILE]`,
  `KARYA_PROMPT_SNAPSHOT=off` (snapshots are on by default: `.karya/prompts/<session>.json`).
- Extension points: `sysprompt.Register(sysprompt.Builder{...})` (every engine) or `(*Toolnexus).AddSection`
  (one engine) for a pinned session section; `(*Toolnexus).Remind(session, text)` for anything that changes
  mid-session (rides before the next prompt or after the next tool result, in `<system-reminder>`).
- Anthropic cache: the system prompt is sent as static + session blocks, both marked (4 breakpoints in
  total). `scope` is not sent: it is not part of the public `cache_control` format.
- Not done: tool `prompt()` / deferral (toolnexus tool tiers own it), `# Environment update` events,
  subagent append prompt, envelope framing signature, per-turn overrides over the wire, token accounting
  by category, snapshot of the tool list (only its hash is recorded, for the replay log).
