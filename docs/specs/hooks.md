# Spec: User-facing Hooks

Status: draft · Owner: core/server · Reference design: leading CLI agent runtime (RE-derived)

## Goal
Expose lifecycle hooks so users/plugins can observe and steer the agent loop: shell commands,
HTTP posts, LLM-evaluated prompts, agentic verifiers, and MCP tool calls.

## Events
Full set: `PreToolUse, PostToolUse, PostToolUseFailure, PostToolBatch, Notification,
UserPromptSubmit, UserPromptExpansion, SessionStart, SessionEnd, Stop, StopFailure,
SubagentStart, SubagentStop, PreCompact, PostCompact, PreModelSwitch, PostModelSwitch,
PermissionRequest, PermissionDenied, Setup, TaskCreated, TaskCompleted, ConfigChange,
WorktreeCreate, WorktreeRemove, InstructionsLoaded, CwdChanged, FileChanged, DirectoryAdded,
MessageDisplay`.

Stdin JSON per event: `{session_id, transcript_path, cwd, prompt_id?, hook_event_name, ...fields}`.
Per-event fields: PreToolUse `{tool_name, tool_input, tool_use_id, mcp_server?}`;
PostToolUse adds `{tool_response, duration_ms}`; SessionStart `{source: startup|resume|clear|compact|fork, agent_type?, model?}`;
SessionEnd `{reason}`; Stop `{stop_hook_active, last_assistant_message?, background_tasks?}`;
UserPromptSubmit `{prompt, source}`; PermissionRequest `{tool_name, tool_input, permission_suggestions?}`.

## Hook types (per entry)
- `command`: `{command, args?, shell: bash|powershell, timeout?(s), onFailure, statusMessage, once?, async?, asyncRewake?, cloud?}`.
  With `args` → exec-form spawn (no shell), `${PROJECT_DIR}`-style var substitution (allowlist only:
  project dir, plugin root, plugin data).
- `prompt`: LLM-evaluated `{prompt ($ARGUMENTS = hook input JSON), if?, timeout?, model?, continueOnBlock?}`.
- `agent`: agentic verifier, timeout default 60s.
- `http`: POST the input JSON, `{url, headers (env-var interpolation restricted), timeout?, onFailure}`.
- `mcp_tool`: invoke a configured MCP server tool.

Shared: `if` (permission-rule syntax filter, e.g. `Bash(git *)` — avoids spawning for non-matching
calls), `onFailure: continue|block` (block ⇒ failure counts as exit code 2), `once`, `statusMessage`,
`async`, `asyncRewake` (background + wake the model on exit code 2).

## Output contract
Stdout JSON: `{continue?, suppressOutput?, stopReason?, decision: approve|block?, reason?,
systemMessage?, hookSpecificOutput?}`.
- PreToolUse/PermissionRequest `hookSpecificOutput`: `{permissionDecision: allow|deny|ask|defer,
  permissionDecisionReason, updatedInput, additionalContext}`. `updatedInput` rewrites tool input
  before execution; `additionalContext` is injected as reminder material (never labeled as error).
- `updatedPermissions`: `{addRules/replaceRules/removeRules, setMode, add/removeDirectories}`.
- Exit codes: 0 = success; 2 = blocking (stderr fed to model).

## Settings & sources
```json
{ "hooks": { "PreToolUse": [ { "matcher": "Write|Edit", "hooks": [ {…type entry…} ] } ] } }
```
Sources precedence: user < project < local < flag < policy. Plugin hooks: `hooks/hooks.json` or
manifest `hooks` key, same format. Guards:
- PreToolUse/PermissionRequest hooks only inside `hooks`; an unloadable hook withholds its whole
  settings entry (it may guard adjacent permission rules).
- `allowManagedHooksOnly`, `disableAllHooks`, `allowedHttpHookUrls` (wildcard allowlist),
  `httpHookAllowedEnvVars`.
- Dedup re-registered hooks by sha256+path; late registration into a running session is refused.
- `async` hooks don't block; `asyncRewake` implies async + model wake on exit code 2.

## Karya integration notes
- toolnexus already has turn-level hook events; map them onto this surface
  (`tool.call → PreToolUse/PostToolUse`, compaction → `Pre/PostCompact`).
- Permission gate (`permit.go`) consults `PermissionRequest` hooks before prompting.

## Acceptance
- All listed events fire with documented stdin; command/prompt/http/agent/mcp_tool each execute.
- `if` filter prevents spawns for non-matching tool calls (test).
- `onFailure:block` blocks the guarded action; `asyncRewake` wakes the model with the reason.
- Settings validation withholds unloadable guarded entries.

## Karya implementation (issue #6)
- Package `core/hooks` (`Dispatcher.Fire(ctx, hooks.Call) hooks.Result`, nil-safe); engine wiring in
  `core/server/hookfire.go`; `/hooks [trust|reload]`.
- Sources: user `~/.karya/karya.json`, project `<folder>/.karya/karya.json`, local
  `<folder>/.karya/karya.local.json`, flag `$KARYA_SETTINGS`, policy `managed-settings.json`
  (`/Library/Application Support/Karya`, `/etc/karya`, `%ProgramData%\Karya`). `KARYA_HOOKS=off` disables all.
- Trust: project and local hooks run only after `/hooks trust` records the sha256 of the folder's hook
  settings in `~/.karya/hooks-trust.json`; any change withholds them again. Folder http hooks never
  expand env vars in headers. The provider key is scrubbed from every hook's input.
- Fired by Karya: SessionStart (first turn of a session in this server), UserPromptSubmit, PreToolUse,
  PermissionRequest (only when the gate would ask), PostToolUse / PostToolUseFailure, Stop (final round;
  block sends the model back, at most 8 times a turn), PreCompact / PostCompact (trigger `auto`),
  SessionEnd (`shutdown`), and since 2026-12-19 every other event except `CwdChanged` and `DirectoryAdded`
  (a session works in one folder); `docs/usage.md` has the table of when each fires and its input.
- Not done: plugin hooks, `statusMessage` display, applying `updatedPermissions` (returned raw for the
  permission-rules owner), `cloud`, manual compaction trigger. Engine gaps: docs/toolnexus-requests/hooks-lifecycle.md.
