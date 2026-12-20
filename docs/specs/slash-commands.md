# Spec: Slash Commands (user-defined prompts)

Status: draft · Owner: core/server · Reference design: leading CLI agent runtime (RE-derived)
Note: Karya currently has NO slash-command system (verified by grep) — this adds it. Skills exist;
commands are the user-facing prompt layer.

## Locations
- User: `~/.karya/commands/**.md`
- Project: `.karya/commands/**.md`
- Plugin commands: same schema from plugin manifests.

## Naming & namespacing
- Command name is path-derived: subdirectories become `:`-separated namespaces
  (`name = relative_path_without_.md joined by ":"`).

## Frontmatter
```markdown
---
description: …            # falls back to first body line
argument-hint: "<pr>"     # shown in the menu
argument-names: [pr]      # positional names
when_to_use: …            # guidance for model invocation
allowed-tools: Bash(git *)  # string or array; placeholders like $PROJECT_DIR resolved
model: inherit | <model>  # "inherit" uses the session model
effort: …
disable-model-invocation: true   # only the user can trigger it
user-invocable: true
version: …
---
Body with $ARGUMENTS placeholders.
```

## Argument handling
- Placeholder expansion: escape `\$`, substitute `$<name>` from positional args,
  `$ARGUMENTS[n]`, `$1…`, and `$ARGUMENTS` (whole tail). If no placeholder is used, args are
  appended to the prompt on a new line. Total budget 4 000 000 chars with a clear error.

## Registry & execution
- Command object: `{type: "prompt" | "local" | "local_jsx", name, description, argument_hint,
  is_hidden, supports_non_interactive, requires}`.
- `type: prompt` → expands to a prompt sent to the model (e.g. an `init` command that returns a
  project-walk prompt). `type: local` → runs local logic. Hidden/deprecated aliases allowed
  (e.g. a removed command keeps an explanatory alias).
- Builtin commands registry alongside user commands; `/reload-skills`, `/reload-plugins` style
  refresh hooks.
- Authorship attribution for project commands (recent git authors) is optional polish.

## Acceptance
- Namespaced discovery from both locations; frontmatter parse + validation; `$ARGUMENTS` /
  `$1` / named expansion; `disable-model-invocation` honored; `allowed-tools` narrowing applied
  to the prompt's turn; budget error at overflow.

## As built (issue #12)
- **Split:** `core/commands` (stdlib + yaml) discovers, parses, expands and matches rules. `karyad`
  (`core/server/commands.go`) owns them: `query commands` lists them as JSON (bodies never sent);
  `submit "/name args"` is expanded server-side, so the terminal, `karya -p` and `karya acp` all run
  them; ACP editors get `available_commands_update` after `session/new`/`load`. The terminal
  (`term/internal/ui/usercmds.go`) only lists them in the slash menu, `/help`, ctrl+p and `/commands`.
  Wire details: `core/wire/PROTOCOL.md` → "User commands".
- **Escape:** `//name …` reaches the model as `/name …` and is never expanded; other `//` lines (code
  comments, `//host/path`) are sent unchanged. Clients send `//` lines as typed.
  `Inject`ed turns (watches, agent messages) are never expanded.
- **Precedence:** terminal builtins > user (`~/.karya/commands`) > project (`.karya/commands`); a
  shadowed file is reported by `/commands`. Project symlinks that leave `.karya/commands` are skipped.
- **allowed-tools:** deny-only narrowing for that turn (both modes, queued turns, sub-agents,
  `call_tool`): never grants, never skips an ask. `Bash(git *)` refuses chained commands
  (`;`, `&&`, `|`, `$(…)`, redirects). `tool_search`, `todowrite`, `skill`, `skill_search` stay
  allowed. Refused (turn error) on ACP/exec agents, which run their own tools.
- **model:** `inherit`/absent = session model; otherwise resolved via the provider registry for that
  one turn (never saved to the session); ACP targets and missing registry are turn errors.
- **Model invocation:** the `slash_command` tool (registered when a model-invocable command exists at
  server start) returns the expansion; `disable-model-invocation` commands are refused.
  allowed-tools/model do not apply to model-invoked commands (already inside a turn).
- **No reload needed:** files are re-read on every list and submit; `/commands` re-lists.
- Not done: plugin commands (no plugin system yet), `effort` (parsed, not applied: no effort knob
  in the engine), git-author attribution.
