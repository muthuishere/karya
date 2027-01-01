# karya ctl: drive a running terminal UI

`karya ctl` lets a script or another agent work a running interactive Karya
UI the way a person would: type, press keys, pick from menus, answer
permission prompts, and read the screen. It is meant for end-to-end tests
and for agents that steer Karya.

Every action is a real UI message (a key press) sent through the UI's event loop
(key presses, then a barrier), so the screen shows exactly what automation
did, and menus, pickers and prompts react as they do to a person.

## How it connects

- Each interactive UI opens a unix socket `~/.karya/run/ui-<pid>.sock`
  (directory 0700, socket 0600) and writes `ui-<pid>.json` beside it:
  pid, folder, session id, session name, start time. Both are removed on
  exit. The entry is written once the UI's event loop runs, so a UI that is
  listed answers. It follows the session's name and id as they change. An
  entry whose socket does not answer is skipped, and deleted once its process
  is gone; neither slows the other commands down.
- Only the owner can connect. On Unix the folder's mode says so. On Windows
  `~/.karya/run` gets a protected access list with one entry, your account:
  files there do not inherit access from the folders above.
- A socket path can have about 100 bytes. With a longer home folder the socket
  goes to a private folder of its own (`/tmp/karya-<uid>-<hash>`,
  `%ProgramData%\karya-<hash>` on Windows); the `.json` entry says where.
- There is no TCP listener. `KARYA_CTL=off` starts the UI without a socket.
- Windows uses the same AF_UNIX socket (Windows 10 1803 and later), not a
  named pipe.
- Protocol: newline-delimited JSON. Request
  `{"cmd":"type","arg":"hello"}`, response `{"ok":true,"data":...}` or
  `{"ok":false,"error":"..."}`. Commands: `type send key menu select
  answer read status session commands queue wait`. A connection can carry any
  number of requests. `wait` has `"wait_ms"`, the longest it may take, and
  answers `{"met":true}` as soon as the condition holds, or `{"met":false}`.

## Choosing the UI

In order: `--pid N`, then `--session NAME|ID` (a session id or name, or a
unique prefix of either; an exact match wins), then `--dir PATH`, then the
only UI whose folder is the current directory. If none or several match,
ctl exits 2 and lists the candidates. Flags can come before or after the
command. Put `--` before text that starts with `-`.

## Commands

| command | does |
|---|---|
| `list [--json]` | running UIs: pid, folder, session name and id, state, model. A UI that does not answer within half a second is listed with the state `?` |
| `status [--json]` | state (idle, working, asking, error), activity (streaming, thinking, or the running tool), running tools and sub-agents, queued prompts, turn elapsed time, token and context usage (with `usage.parts`, the estimated split of the context by cause: system prompt, each rules file, tools, each MCP server, messages), model, mode, session name and id, and project MCP servers held back until `/mcp trust` (`mcp_untrusted`) |
| `commands [--json]` | the slash commands this UI accepts, with their arguments |
| `type TEXT` | types into the input box, one key per character |
| `send [--queue] TEXT` | types and presses enter. Slash commands work. While a turn runs, the server queues the prompt as it does for a person; `--queue` refuses when idle |
| `key NAME...` | presses keys: `enter esc tab shift+tab up down left right pgup pgdown home end backspace ctrl+c ctrl+p ctrl+a shift+enter`, single characters |
| `menu [--json]` | the open surface, its items and the selected index |
| `select TEXT\|INDEX` | arrows to an item of the open menu or prompt, then enter |
| `approve [--always]` / `deny` | answers the pending permission prompt |
| `read [--json] [--lines N]` | the screen as plain text (no ANSI), then the status fields, the input box, the open surface (`surface`: kind, title, items, selected) and the last assistant message |
| `wait COND [--timeout 120s]` | COND is `idle`, `working`, `asking`, `error`, `menu` (open and loaded), `queue-empty` or `text:SUBSTRING`. Exit 0 when met, 3 on timeout |
| `session [--json]` | the session's user and assistant messages |
| `queue list\|clear` | prompts waiting behind the turn (`clear` is not supported yet: the server has no message to drop them) |

Exit codes: 0 ok, 1 the UI refused or could not be reached, 2 bad usage or
no single target, 3 wait timed out.

## Coverage

`menu` and `read --json` describe surfaces generically. Every picker is one
type, so a new picker is covered without a new ctl command.

| surface | how to drive it | test |
|---|---|---|
| input box | `type`, `key backspace`, `read` (`input`) | e2e TestCtlDrivesTUI |
| prompt and reply | `send`, `wait idle`, `read` (`last_assistant`), `session` | e2e |
| slash dropdown | `type /th`, `menu` (kind `slash`), `select /theme` | ui TestCtlTypeMenuSelectAnswer |
| @file dropdown | `type @ma`, `menu` (kind `mention`), `key enter` or `select @main.go` | e2e TestMentionMenuInsertsFile |
| slash commands | `commands`, `send /name x`, `send /clear skip`, output read with `read` | e2e (commands) |
| model picker (`/models`, `/model`) | `send /models`, `wait menu`, `menu`, `select m1` | e2e |
| providers (`/provider`) | `send /provider`, `menu`, `select` | e2e picker walk |
| themes (`/theme`, live preview) | `send /theme`, `select` or `key esc` | e2e picker walk |
| usage (`/usage`, tabs) | `send /usage`, `key tab` (menu `tab`) | e2e picker walk |
| context, skills, MCP, tools (`/context /skills /mcp /tools`) | `send`, `menu` (tabs) | e2e picker walk |
| command palette (`ctrl+p`) | `key ctrl+p`, `select` | e2e picker walk |
| sub-agents (`ctrl+a`, full-screen view) | `key ctrl+a`, `select`; the view is menu kind `agent`, `key esc` returns | not covered by a test (needs a sub-agent run) |
| permission prompt | `wait asking`, `menu` (kind `prompt`), `approve [--always]`, `deny`, `select` | e2e (approve, deny), ui (always) |
| question or hook ask | same as the permission prompt; `type` an answer then `key enter` for free text | ui |
| mode (default, plan or bypass) | `key shift+tab`, `status` (`mode`) | e2e |
| scroll and transcript | `key pgup pgdown ctrl+end` | not covered by a test |
| sessions and resume | `send /sessions`, `read`; `send /resume ID` | not covered by a test |
| queued input | `send --queue`, `queue list`, `wait queue-empty` | e2e |
| rename and new session | `send /name x`, `send /clear skip`; `list` and `--session` follow | e2e |
| `/connect`, external editor | hand the terminal to another program: not reachable through ctl | none |
| mouse click, wheel, selection; clipboard paste | not reachable (keys only); history recall works with `key up` | none |
| worktree exit prompt (`--worktree`) | runs after the UI and its socket close: not reachable | none |
| cancel and quit | `key esc` cancels a turn; `key ctrl+c` or `send /quit` exits | e2e (quit removes the socket) |

Not reported: a `compacting` state, code mode on or off, the harness, and
background jobs. `status` has no field for them; `read` shows the screen,
whose status line names code mode and any harness other than `standard`.

## Windows

Everything above works the same on Windows. Measured on Windows 11 (26300,
ARM64): a command takes 35 to 65 ms, nearly all of it the start of
`karya.exe`. A waiting `karya ctl wait` returns about 4 ms after the UI
changes.

`list --json` prints the folder as JSON, so its backslashes are doubled: parse
it, do not search it for a path.

```powershell
$ErrorActionPreference = 'Stop'
$dir = (New-Item -ItemType Directory (Join-Path $env:TEMP "karya-e2e-$PID")).FullName
Set-Location $dir

# a UI in a window of its own
Start-Process karya -ArgumentList '-n', 'e2e' -WorkingDirectory $dir
while (-not ((karya ctl list --json | ConvertFrom-Json) | Where-Object folder -eq $dir)) { Start-Sleep -Milliseconds 200 }

karya ctl send "write hello.txt with the word hi"
karya ctl wait asking --timeout 60s
if ($LASTEXITCODE -eq 0) {
  karya ctl menu
  karya ctl approve
}
karya ctl wait idle --timeout 120s
(karya ctl read --json | Out-String | ConvertFrom-Json).last_assistant
if (-not (Test-Path hello.txt)) { throw 'hello.txt was not written' }

karya ctl --session e2e key ctrl+c
```

## Example: a bash e2e script

```bash
#!/usr/bin/env bash
set -euo pipefail
dir=$(mktemp -d) && cd "$dir"

# a UI in a tmux window (any terminal works; ctl needs no tmux)
tmux new-session -d -s karya-e2e "karya -n e2e"
until karya ctl list --json | grep -q "$dir"; do sleep 0.2; done

karya ctl send "write hello.txt with the word hi"
if karya ctl wait asking --timeout 60s; then
  karya ctl menu
  karya ctl approve
fi
karya ctl wait idle --timeout 120s
karya ctl read --json | jq -r .last_assistant
test -f hello.txt

karya ctl send /models
karya ctl wait menu
karya ctl select 0

karya ctl type "draft"
karya ctl read --json | jq -e '.input == "draft"'

karya ctl --session e2e key ctrl+c
tmux kill-session -t karya-e2e 2>/dev/null || true
```
