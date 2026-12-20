# Spec: Session UX (named sessions, keybindings, status line, output styles, deep links, file downloads)

Status: draft · Owner: term + core · Reference design: leading CLI agent runtime (RE-derived)

## 1. Named sessions
- Set via `-n/--name <name>` or a `/rename <name>` command; empty arg auto-generates a name from
  the conversation (schema `{name}`).
- Uniqueness: names are machine-wide among **live** sessions; acquisition yields
  `{name, outcome: yielded | superseded, transcript_updated}`; message:
  "Session renamed to: X ("Y" is held by another live session on this machine)".
- Shown in the prompt box / terminal title surface and the resume picker; recorded in the
  transcript ("The user named this session \"X\""); carried across relaunches via the safe
  relaunch-flag set; also exposed in the status-line payload (`session_name`).

## 2. Keybindings
- Config: `~/.karya/keybindings.json`; schema
  `[{"context": "Global"|"Chat"|"Autocomplete", "bindings": {"ctrl+e": "chat:externalEditor"}}]`;
  `null` unbinds. Validated on load; unknown context / reserved-shortcut warnings to the debug log.
- Default: chat-context `ctrl+e` → external editor.
- Key parser: chords (`ctrl+k ctrl+t`), modifiers ctrl/alt/shift/meta/super, aliases
  opt/option/cmd/win/esc/return/del/space/arrows.
- `/keybindings` command opens the file.
- Terminal-level extras: install a shift+enter binding into VS Code's keybindings (backup +
  idempotent, never overwrites a different existing binding); Terminal.app "Option as Meta" via
  defaults write with an undo note.

## 3. Status line
- Custom: `statusLine` shell command in settings; receives a JSON object on stdin:
  `{session_id, session_name, model:{id, display_name}, workspace:{current_dir, project_dir,
  added_dirs, git_worktree, repo}, version, permission_mode, usage:{five_hour?, seven_day?,
  spend_limit?}}`; output rendered as the status line. Settings hot-reload restarts it.
- Built-in default: model indicator, permission-mode indicator, context %, vim mode, output style;
  lower-priority-mode hint line supports `{reset}` / `{percent}` templates.

## 4. Output styles
- `/output-style [style]` lists or switches styles; active style is injected as an
  `output_style_instructions` attachment and **survives compaction** (re-attached on the next
  turn). Default from settings; reloadable without restart.

## 5. Deep links
- Scheme handler: macOS URL-handler app; Windows registry `HKCU\Software\Classes\<scheme>\shell\open\command`
  with `--handle-uri %u`; Linux `.desktop` Exec. At startup, `--handle-uri` is extracted; **reject
  any arguments after the URI** ("unexpected arguments after the URI… extra arguments indicate
  argument injection via the URL").
- Actions: `open` → params `{cwd?, repo?, query?, last_fetch_ms?}` — cwd direct, else resolve a
  local clone of `repo` (fallback home), then launch a terminal session; `install-plugin` →
  `{plugin, marketplace_source}`.
- Companion flags carried into the launched session: `--deep-link-repo`, `--deep-link-cwd-b64`,
  `--deep-link-last-fetch`, `--prefill`, `--prefill-b64` (shell-safe base64url); settings gate
  `deep_link.disable`.

## 6. File downloads (`--file`)
- Flag takes `file_id:relative_path` pairs (cap ~20 per call). At startup, fetch bytes from the
  filestore and stage to the relative path: staging pipeline with per-file credentials and
  rename-safety (inode/birthtime/size checks); sweep stale temp stage files; never overwrite
  (numbered names).
- Tool-side: task-produced files fetched/saved via task id + file id with `save_as`.

## Acceptance
- Named-session uniqueness across two live sessions on one machine; name in resume picker.
- Keybinding parse/unbind/chords; invalid file warns, session continues.
- Status line stdin JSON matches schema; hot-reload restarts the command.
- Deep link: no-args-after-URI enforcement; open-by-cwd and open-by-repo flows.
- `--file` staging with overwrite protection and stale temp sweep.
