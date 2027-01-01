# Using Karya

## Commands

```
karya                         terminal UI for this folder (-n NAME, -c, --resume ID, --resume-global, --bypass, --model <provider/model>)
karya continue ["prompt"]     the same as -c; a prompt is sent to the continued session
karya resume [ID]             the same as --resume ID; without an ID, pick a session
karya -p "prompt"             one prompt, printed (--model <provider/model>, --max-turns <n>, --harness <mode>, --mode default|plan|bypass, --output-format text|json|stream-json, --trust-project-mcp; KARYA_MAX_TURNS)
karya ask "prompt"            same as -p
karya ask --json "prompt"     one JSON object; .final_output is the answer
karya code check|ops          Code Mode script checks (docs/code-mode.md)
karya ctl ...                 drive a running UI from scripts (docs/ctl.md)
karya init                    find what this machine has, write a default model, import the rest (--yes, --dry-run, --json)
karya connect                 add a provider key
karya providers test <id[/model]>   check a provider with one tiny request (--json)
karya rewind [N]              go back N prompts in the newest session (--resume ID, --json)
karya export [path]           write the newest session as Markdown (--session ID)
karya thread <cmd>            persistent threads: list, spawn, send, read, watch, stop, archive
karya mcp                     serve the thread tools over MCP stdio
karya acp                     Agent Client Protocol on stdio, for editors
karya usage clean [--apply]   find (and remove) test rows in the usage ledger
karya doctor                  check the setup: disk access, server, keys, MCP (--json, --dir, --open-settings)
karya serve                   the folder's server in the foreground (normally started for you)
karya --version
```

One-shot examples:

```
karya ask "explain the changes in this repository"
karya ask --json "summarize the failing tests" | jq -r .final_output
karya -p -c "and now fix them"            # continue the last session
```

The JSON object has `session`, `turn`, `status`, `error`, `text`, `final_output` (same as `text`), `tool_calls` and `usage`. The session id also goes to stderr, so a pipe gets clean JSON.

## Models

- **Config:** `~/.karya/karya.json` (machine) and `<folder>/.karya/karya.json` (folder). Keys are references only: `sec:NAME` or `env:NAME`.
  ```json
  {"model":"openrouter/x-ai/grok-4.7","provider":{"openrouter":{"key":"sec:OPENROUTER_API_KEY"}}}
  ```
- **Picker:** `/models` opens it. The list is kept for a day: an older one is shown at once and updated in the background. "Reload models" asks every provider now.
- **A pick sticks.** The model you pick becomes this folder's default for new sessions, and survives a server restart. A continued session keeps the model it ran on. It is stored in `<folder>/.karya/session-models.json` (the key `@last` is the folder default).
- **Text CLIs** (exec providers such as `agy`) list their models through `modelsCmd` and get the chosen one through `modelArgs`. `agy` uses `agy models` and `--model {model}`. See `docs/exec-provider.md`.
- **Check a provider:** `karya providers test <id|id/model> [--json]` lists its models, sends one `max_tokens: 1` request through the same URL, headers and key a session uses, and prints `status`, `latency_ms` and the model's `window`. Exit 0 ok, 1 failed (a 401, 402 or 429 says what to do), 2 usage or not an http provider.
- **A changed key needs `/reload`.** A running server read the key when it started; after you change it (`karya connect`, an edited env var or vault entry), run `/reload` in the UI.
- **Compaction window:** a model's window from its list is used for compaction when it is below the 128k default, so a 32k model compacts near 32k. A larger listed window (1M) does not move compaction; set `context` to opt in.

## Usage and cost

Run `/usage` in the terminal to view the session's token usage and cost ledger. Karya ships default rates and merges overrides from `~/.karya/prices.json`. Rates are in USD per 1M tokens and support `*` wildcards:

```json
{
  "models": {
    "my-custom-model*": { "input": 1.00, "output": 4.00, "cache_read": 0.10, "cache_write": 1.25 },
    "my-local-provider/*": { "na": true }
  }
}
```

Unknown models report `unknown` (never `$0` estimated), and local or subscription models marked `"na": true` report `na`.

The ledger is `~/.karya/usage/YYYY-MM.jsonl`, one line per model call whose provider reports usage or that failed, with the provider and model the call really used and what it was for. `/usage` splits its totals by that role: `main`, `child` (sub-agents and hook agents), `thread`, `observer`, `summary` (compaction and handover), `hook`, `web` (`web_fetch` reading a page), `huddle` and `dream`. Up to v0.1.8 only `main` calls were written, so older periods show too little. A call that got no response, was refused, carried an error, broke off or was interrupted is written with `"ok": false`; `/usage` shows these as failed, apart from the calls that completed, and adds only the tokens the provider reported for them. Each retry or fallback attempt is its own line. ACP agents make their own model calls and Karya cannot read their token counts yet, so each prompt sent to one is written with `"unknown": true`: `/usage` counts them as calls with unknown tokens and leaves them out of the token and cost totals (a total of nothing else reads as unknown). Exec agents' calls are not written.

Up to v0.1.8, running Karya's own tests added fake calls to it. `karya usage clean` shows how many there are and changes nothing; `karya usage clean --apply` removes them. It only takes rows whose folder is one `go test` makes (`/tmp/TestName123/001`), moves each changed file to `~/.karya/usage/backup` first, and is safe while servers are running.

## karya init: reuse what other agents have set up

`karya init` first shows what Karya already reads: rules files, skills, MCP servers, installed agent CLIs, provider keys by name (ready or missing), Ollama and LM Studio, and crossmem. Then it lists what it would write, asks, and writes two things:

- **A default model** in `~/.karya/karya.json`, when no config names one: the first provider that is ready. Your other settings in that file stay. A file with comments is left alone, and you get the line to add.
- **One extension folder**, `~/.karya/extensions/imported/`, with:
  - MCP servers from Codex (`~/.codex/config.toml`).
  - Agents and commands from Claude Code (`~/.claude/agents`, `~/.claude/commands`) and opencode (`~/.config/opencode/agent`, `command`).
  - Skills in `~/.agents/skills`, `~/.claude/skills`, `~/.config/opencode/skills` and `~/.codex/skills` that are not read, because Karya uses one folder per scope.

Rules of the import:

- It reads your home folder only. A project's MCP servers and hooks stay behind `/mcp trust` and `/hooks trust`. Foreign hooks are not copied.
- No literal secret is copied. A server whose env, headers, arguments or URL hold what looks like one is left out, and the report names the field, never the value. Environment references are kept. The check errs towards leaving out; add such a server by hand.
- Conversion drops what Karya cannot honour, such as model aliases. An agent's tool limits are kept or made narrower, never wider.
- `imported` has the lowest precedence. Delete the folder to undo. Run `karya init` again to refresh it; a `disabled` file in it is kept. Restart the folder's server to load new MCP servers and skills.

`--yes` writes without asking, `--dry-run` and `--json` only report. Without a terminal nothing is written unless you pass `--yes`.

## Karya's files in your project

Karya keeps its sessions, log and prompts in `<folder>/.karya/`. It writes a `.gitignore` there once, so git does not list them. Files you share on purpose still show: `karya.json`, `settings.json`, `models.json`, `skills.json`, `agents/`, `commands/`, `extensions/` and `output-styles/`. Change that `.gitignore` as you like; Karya does not touch it again.

## The server's log

Each folder's server writes `.karya/karyad.log`. A start begins with the Karya version. Lines about a session carry its id, so `grep <id> .karya/karyad.log` gives its history. A request the provider refuses is logged with the model that refused it, the status, the error's type and code, and the field it is about (`messages.2.content.0`). A provider's message can quote your prompt, so the log keeps only its ordinary error words, with `[…]` for the rest, and leaves the whole message out when it can't tell what is quoted. The full message is in the UI. Skills that were skipped or have too long a description are one line per start.

## Continue and resume

```
karya continue                  this folder's newest session (same as karya -c)
karya continue "now fix them"   continue it and send this prompt
karya resume <id>               one session (same as karya --resume <id>)
karya resume                    pick a session
```

- The UI attaches as it starts: it shows the session's last messages (about 10 prompts; saved tool calls as one line each, nothing runs again), says which session it is, and `karya ctl status` reports it. `/resume <id>` shows the same. `/export` writes the whole conversation.
- The same flags work (`--model`, `--bypass`, `-n`, ...), before or after the prompt.
- An unknown id is an error and no session is made. With no earlier session, `karya continue` says so and starts a new one.
- A word Karya does not know (`karya contniue`) is an error.

## Resume across agents

`karya --resume-global` (alias `--resume-all`), or `/resume-global` inside the UI, opens a picker of this folder's sessions: Karya's own and the ones from other coding agents (claude, codex, copilot, devin, opencode), newest first, with each row's first and last question. Karya rows show first, with their first and last question; the foreign rows join when crossmem has listed them, which can take a few seconds on a large store.

- **Karya row:** resumes the session, the same as `--resume ID` and `/resume`.
- **Other agent's row:** the server reads that session with `crossmem export` and saves its questions and answers as a **new Karya session**. The first question starts with `[imported from <agent> session <id>]`, so the transcript shows where it came from. The original session is not changed. Nothing is imported unless you pick the row.
- **Sized to fit.** The import keeps the newest exchanges within half the model's compaction point (30000 tokens when unknown), cuts one answer at 8000 tokens, and says how many exchanges were left out.
- **Marked lower-trust.** The first question says the history is another agent's transcript, not Karya's own work, with unverified claims about the files. The new session is named `<agent>: <first question>`, and the picker shows it as `karya (from <agent>)`.
- **Needs `crossmem` on PATH.** Without it the picker lists only Karya's sessions and says why.
- **`--resume` and `/resume` stay Karya-only** and never call crossmem.
- **Not yet:** a read-only view of a foreign session (the issue asks for it; only import is built), continuing in the other agent's own session (ACP `session/load`), and agy sessions (crossmem has no agy store yet).

## Fallback

Off by default. In `~/.karya/karya.json` (a folder config can only turn it off; `KARYA_FALLBACK=off` also does):

```json
"fallback": {
  "enabled": true,
  "models": ["openrouter/x-ai/grok-4.7", "agy/gemini-3.8-flash-high", "ollama/qwen3:30b"],
  "on": ["credit", "auth", "rate", "network", "overload", "stuck"],
  "stuck_rounds": 6,
  "resume_after_rate_limit": true
}
```

When a turn fails for a listed cause, the session moves to the next model in `models` (one that is not the current one and was not tried this turn) and continues the same task; the work already done stays in history. The notice reads `<from> failed (<cause>): switching to <to>`. At most one switch per listed model; when all fail, the last error is shown.

| cause | meaning |
|---|---|
| `credit` | 402, or a 403 that mentions credit, balance, quota or billing |
| `auth` | 401 / 403 |
| `rate` | 429 |
| `overload` | 500 / 502 / 503 / 529, after the client's own retries |
| `network` | connection refused, DNS failure, timeouts at the network layer |
| `stuck` | `stuck_rounds` rounds in a row repeat the same tool calls, or say nothing |

Cancels, run timeouts and context overflow never switch (overflow is compaction's job).

The session stays on the fallback model; the status line shows `↪ <model>` and `karya ctl status --json` has `fell_back_from`. A new session uses your own pick again. With `resume_after_rate_limit` and no fallback model left, a rate limit waits for `Retry-After` (default 60 s, at most 15 min) and runs once more; `/retry` ends the wait now, Esc cancels. `KARYA_FALLBACK_MODELS` (same-provider models on overload) still works beside this.

## ACP agents: failed, cancelled and silent turns

- A turn an ACP agent does not finish (an error, or Esc) is saved anyway: your prompt, then one message with the text so far, the tool calls with shortened results, and why it stopped. The next prompt, to any model, sees it.
- After an error, the agent's process is replaced and gets that history with your next prompt. After Esc it is kept if it ends its prompt within 5 seconds, and replaced otherwise.
- An agent ends with its whole process tree (`npx` and what it started) when its session or the server ends, even a killed server.
- A silent agent is not stopped, as a long tool call can be quiet. After 2 minutes (then 4, 8, …) a line says how long it has sent nothing; Esc stops the turn. A permission question that is not answered for 30 minutes is refused.
- An ACP agent running a thread follows the thread's permissions: a foreground thread asks you, a background one is refused what needs asking (use bypass mode to allow it).

## Export: save a session as Markdown

- In the terminal: `/export` writes the session to `karya-session-<short id>.md` in the folder; `/export notes/today.md` writes there instead (relative to the folder, or an absolute path). An existing file is overwritten.
- Without a terminal: `karya export [path]` exports the newest session, or `--session <id>`. Exit 0 ok, 1 failed, 2 bad usage.
- The file has a header (title from the first prompt, session id, date, model), then each prompt, each reply, and each tool call with its arguments on one line and its result clipped to 2000 bytes. The system prompt is not included. Whatever was typed or read in the conversation is in the file, so check it before sharing.
## Mention a file with @

Type `@` at the start of a word in the input box and a menu lists the files of the session folder that match what follows (`@ma` finds `main.go`, `@srv/hand` finds `server/handler.go`): file names that start with it first, then names and paths that contain it, then paths with its letters in order. Case does not matter. Up and down choose, tab or enter inserts `@path ` in place of what was typed, esc closes the menu and keeps the text.

The prompt is sent as typed: the model sees `@path` and reads the file with its own tools; the content is not pasted in. An image is the exception: `@shot.png` is attached, as in [Paste an image](#paste-an-image), and the model sees its full path. In a git repository the list is what git tracks plus untracked files that are not ignored; elsewhere the folder is walked, skipping `.git`, `node_modules` and dot-directories. The list is read each time the menu opens and stops at 5000 files. The menu follows the word at the end of the input.
## Paste an image

Paste an image, or drop an image file on the terminal, and the input box shows `[Image #1]` where the cursor was; type before and after it as usual. The model gets the image itself, scaled down if it is large, with the path of the file.

- **ctrl+v** reads the clipboard: a copied image, a file copied in Finder, or text. While it reads, `[Pasting #1…]` holds the place and you can go on typing; Enter pressed meanwhile sends the prompt as soon as the paste has landed. Deleting the placeholder drops the paste.
- **Your terminal's own paste** works when it hands over the image as a file path: plain, quoted, with backslash escapes, as `@/path/shot.png` (some multiplexers do this) or as a `file://` URL.
- The same path forms in a `karya -p` prompt, a queued prompt or a thread attach the image too. They must be absolute or start with `~/`, or be an `@` mention relative to the session's folder (`@shot.png`, `@docs/my shot.png`). For a thread that is the thread's own folder: in a worktree, the worktree's copy. PNG, JPEG, GIF and WebP, up to 30 MB each and 20 per request.
- An ACP agent that accepts images gets the image; one that does not, and a CLI (`exec`) provider, get the file path only.

Only images you name yourself are attached: in a prompt you type or paste, in a command's arguments, in `karya -p` and `karya thread`, or in your editor through `karya acp`. A path that comes from anywhere else stays a path: a reminder, a command file, a hook, a watch, another agent's message, `karya mcp` and the HTTP API. A thread prompt the model writes may attach an image only if you already named that file in the session. Words sent with `karya ctl send`, `karya -p` or `karya thread` count as yours even when a model runs the command in bash: it could already read and send the file itself. Karya saves which images each prompt may carry in `.karya/prompts/images/<session>.json`; a prompt from v0.1.8 or older has no such record, so a path in it is not attached later (images already in its history stay). After an update, restart terminals that were already open: an older one does not tell the server what you typed, so its images are left out, with the note.

When an image is not sent, a note says so and why: you did not name it, the mentioned file is not there, the agent takes text only or is working ([messages](#messages-to-and-from-running-agents) are text), the file is damaged or too big, or the model refused images earlier in the session. After a refusal Karya stops attaching images in that session until you pick a model with `/model`. A model that accepts an image and ignores it cannot be told apart from one that looked at it.

Up and down move the cursor through a prompt that wraps over several rows; from the first row up recalls older prompts, and down from the newest one brings back what you were typing.

The cursor is your terminal's own, with the shape, colour and blinking you set there. It is where typing goes: in the input box, or in the search line of an open picker. It is hidden where keys choose or scroll instead: on a permission prompt's options until you type an answer, and in a sub-agent's view.

## Compact: shrink the context now

Karya compacts by itself when the context is nearly full. It keeps the newest work as it is, up to half of the context, and summarizes the rest. In one long turn that means your prompt, a summary of the steps so far and the newest steps. It only does so when that frees at least a tenth of the context, and otherwise tries again when the context has grown by another twentieth of the window.

`/compact` does the same on demand, with the same summary call:

- `/compact` folds everything before your newest prompt into a summary; the newest prompt and its answer stay as they are. With only one prompt in the session, the work after it is summarized. `/compact keep the test names and the open bug` adds that to the summary request.
- It answers in one line: `compacted: 14 messages → 4, about 9200 tokens → 1100.` Token counts are estimates.
- It refuses while a turn is running, on a session with no messages, when a summary would not be smaller ("nothing to compact"), and for ACP or exec models (the agent owns its history). A failed summary leaves the history unchanged.
- A summary may use the model's whole output limit (`maxOutput`). One that is still cut off there, or comes back empty, counts as failed and is never saved, by `/handover` neither. When that happens during a turn, the turn goes on with the full context, and Karya tries again only after the context has grown by a twentieth of the window.
- An image from an earlier prompt that goes into the summary is no longer seen by the model, and a note says so; paste it again if you still need it. The newest prompt keeps its images, also when a long turn is compacted.
- Nothing is deleted from disk: the session log keeps every message. `PreCompact` and `PostCompact` hooks fire with `trigger: "manual"` and your text as `custom_instructions`.
- From a script: `karya ctl send "/compact"` to a running terminal.

## Rewind: go back when a session is stuck

If a session keeps failing on every message (a bad compaction summary, a corrupted reply), go back to an earlier point instead of waiting for a fix:

- In the terminal: `/rewind` drops the last prompt and everything after it; `/rewind 3` drops the last three. The dropped prompt comes back in the input box to edit and resend. The lines above stay on screen but are no longer sent.
- Without a terminal: `karya rewind [N]` does the same to the newest session, or `--resume <id>`; `--json` prints `{session, ok, prompt, output}` for scripts. Exit 0 ok, 1 refused (for example a turn is running), 2 bad usage.
- Files go back too. Before `edit`, `write`, `apply_patch` or `notebook_edit` changes a file, Karya saves its content (or that it did not exist) in its own history under `.karya/file-history/<session>/`, next to the session store. Git is not needed. A rewind puts every file the dropped prompts changed back to its state before the earliest of them: edited files get their old content, created files are removed, deleted files come back. The rewind output names the files it restored.
- Not restored: changes made by `bash` (or any other command), changes made by a thread's worker in its own session, files larger than 2 MB or not regular files (the output names these), and turns from before a compaction. A file you edited by hand after the model did is overwritten with the saved content.
- It refuses while a turn is running and for ACP or exec models (the agent owns its history). No message is deleted from disk; the session log keeps every one.
- The footer shows `code on`/`code off` (Code Mode for this session) and the build version.

## State: working, input needed, idle

Karya says what each session is doing, so a tab, a dashboard or a script does not have to guess:

- `working`: a turn is running.
- `input_needed`: the turn is waiting for you (a permission prompt or a question).
- `idle`: nothing is running; it is your move.

Where to read it:

- `karya -p --output-format stream-json` prints `{"kind":"state","state":"working"}` lines among the others; `idle` comes just before the final `done`, unless another turn is already waiting (a finished thread's report starts one).
  Threads the turn starts have lines too, such as `{"kind":"thread_status","thread_id":"thr-…","status":"running","text":"<name>"}`: `running` when a thread's turn starts, `input_needed` when it asks the main agent something, `running` again once it is answered, and `idle`, `incomplete` or `error` when its turn ends. Only `done` ends your prompt; a thread still working then has no more lines. Skip any `kind` your script does not know.
- `karya ctl status` shows the terminal's state (`--json` for scripts).
- Hooks: `UserPromptSubmit` (working), `Notification` (input needed; its input has `notification_type: "input_needed"` and the question in `message`) and `Stop` (idle). A `Notification` hook that plays a sound or posts a message is the way to be called back to a waiting session.
- Over the wire protocol: the `state` event, `attached.state`, and the `state` query (`core/wire/PROTOCOL.md`).

## Your own system prompt

Set these before the folder's server starts. Each takes the text, or a file with `_FILE` added to the name (not both):

- `KARYA_APPEND_SYSTEM_PROMPT` adds your text at the end of Karya's prompt.
- `KARYA_SYSTEM_PROMPT` replaces Karya's instructions and the project rules with yours.

```sh
KARYA_APPEND_SYSTEM_PROMPT_FILE=~/my-rules.md karya
```

A session keeps the prompt it started with. An agent CLI uses its own prompt, so these do not apply to it.

## Hooks: what a hook can change

- Events that fire, on every harness (`standard`, `freehand`, `codemode`; the shell tool is `bash` to a hook, and the matcher `Bash` matches it):

  | Event | When | Extra input |
  |---|---|---|
  | `Setup` | once when the server starts for a folder | `trigger`, `project_dir` |
  | `InstructionsLoaded` | once per rules file read at startup (`AGENTS.md`, `CLAUDE.md`) | `file_path`, `scope` |
  | `SessionStart`, `SessionEnd` | first turn of a session; server shutdown | `source`; `reason` |
  | `UserPromptExpansion` | a typed `/command` became a prompt; exit 2 refuses the submit | `command`, `args`, `expanded_prompt` |
  | `UserPromptSubmit` | before a prompt goes to the model | `prompt` |
  | `PreToolUse`, `PostToolUse`, `PostToolUseFailure` | around every tool call | `tool_name`, `tool_input`, `tool_response` |
  | `PostToolBatch` | after a model round that ran tools | `tool_calls[] {tool_name, tool_use_id, is_error}` |
  | `PermissionRequest` | before Karya would ask you | `tool_name`, `tool_input` |
  | `PermissionDenied` | you refused a call | `tool_name`, `tool_input`, `reason` |
  | `Notification` | a turn is waiting for you | `notification_type`, `message` |
  | `MessageDisplay` | the model finished a message | `message`, `final` |
  | `TaskCreated`, `TaskCompleted` | an item is new on the todo list; an item became done | `task` |
  | `Stop`, `StopFailure` | the turn ends; the turn failed | `last_assistant_message`; `error_type` |
  | `PreCompact`, `PostCompact` | around compaction | `trigger` |
  | `SubagentStart`, `SubagentStop` | around a sub-agent | `agent_type` |
  | `PreModelSwitch`, `PostModelSwitch` | `/model` picks another model; exit 2 on the first refuses it | `from`, `to` |
  | `ConfigChange` | `/hooks reload`, `/hooks trust`, `/reload` | `source` (`hooks`, `providers`) |
  | `FileChanged` | a file watch (`watch_add kind=file`) saw a change | `file_path`, `watch_id` |
  | `WorktreeCreate`, `WorktreeRemove` | a thread's worktree is made or removed by the server; a `WorktreeCreate` hook that prints a path makes the worktree itself | `name`, `worktree_path`, `branch` |

  `CwdChanged` and `DirectoryAdded` are accepted names that never fire: a session works in one folder. `/hooks` and the startup notice say so for a hook set on them.
- A command hook runs in `bash`, or `sh`; on Windows in `pwsh`, or Windows PowerShell. The exit code of its last program is the hook's exit code. In PowerShell, a cmdlet that fails as the last step after a program failed gives that program's code; end with `exit 0` or `exit 1` to decide it yourself. A program with a quoted path needs `& "C:\\my hooks\\check.exe"` there. A hook with `args` starts its program without a shell, the same on every system.
- A `PreToolUse` hook that exits 2 stops the call, and its stderr is what the model is told. A command that exits non-zero is a failed call (`PostToolUseFailure`), also on `freehand`.
- `UserPromptSubmit` can answer `{"hookSpecificOutput":{"updatedPrompt":"..."}}`. That text is what the model gets and what is saved. The transcript shows a notice with the original and the new text. An empty `updatedPrompt` is ignored, a block still ends the turn, and when several hooks rewrite, the last one in configuration order wins.
- `PostToolUse` and `PostToolUseFailure` can answer `{"hookSpecificOutput":{"updatedToolOutput":"..."}}`. When non-empty, it replaces the tool result's output (before any `additionalContext` notes are appended) across main turns, sub-agents, and Code Mode calls. An empty `updatedToolOutput` is ignored, and when several hooks rewrite, the highest-precedence hook (last in configuration order) wins.
- `StopFailure` runs once when a turn ends in an error (a provider 400, a bad key, a rate limit). Its input has `error_type` (`invalid_request`, `auth`, `rate_limit`, `overloaded`, `other`), `status`, `message` (the provider key is removed, capped at 500 characters) and `model`. A prompt blocked by a hook does not fire it.

## Sub-agents and the session's context

On the `standard` harness the model can hand work to a sub-agent with the `task` tool: `general`, `explore`, `advisor`, or a type you define in `~/.karya/agents/<name>.md` or `<folder>/.karya/agents/<name>.md`. A sub-agent starts with a clean context and returns only its final report, so the main conversation does not fill up with its tool output.

A sub-agent is not cut off from the conversation that started it. Every sub-agent has one extra tool, `session_context`, which reads the parent session on demand:

| Call | Returns |
|---|---|
| no arguments | how many messages there are, everything the user asked, and the latest 8 messages |
| `query: "words"` | the messages that mention those words |
| `from: 12, count: 5` | those messages in full |

So the main agent writes a short brief, and the sub-agent pulls the decisions, file names or errors it needs instead of having them pasted in or guessing. The tool is read-only, and the main agent does not have it. The `advisor` type still gets the transcript in its prompt as before. Threads (`thread_spawn`) have the tool too, except forks, which start with the conversation already.

A sub-agent may work for 25 rounds (model calls), or for `KARYA_MAX_TURNS` when that is lower. Set `KARYA_SUBAGENT_MAX_TURNS` to give every type another limit, or `max_turns: 20` in an agent's file for that type. At its limit, or when its context is nearly full, a sub-agent gets no more tools and is asked for a final report of what it has. The main agent gets that report with a line saying the work was stopped, or, from a model that never writes one, what the sub-agent said along the way.

## Messages to and from running agents

A thread or a `task` sub-agent can be reached while it works, and can write back without ending. Every agent has a mailbox:

- A message to a working agent is read before its next model call. Nothing is interrupted. If its turn ends first, a thread starts another turn with the message; a `task` sub-agent's report includes the message it did not read. That also holds for one that arrives while a sub-agent at its limit writes its final report; messages never give it more rounds.
- A message to an idle thread starts a turn, as before.
- A message to an agent that waits on a question is the answer.

The send says which one happened: `Queued`, `Delivered` or `Answered`.

| From | How |
|---|---|
| the terminal | open the thread (`ctrl+a`) and type; or `/tell <agent> <message>` for any thread or running sub-agent; or `m` in a running sub-agent's view |
| a script | `karya thread send <thread> "message"` (`--json` adds `delivery`). `<thread>` is an id, found in any session of the folder, or a name, which needs `--session <id>` unless the session is `default` |
| the main agent | the `thread_send` tool, with a thread's id or name, or a background task's id (`bg-1`) |
| a thread or sub-agent, to the main agent | the `message_parent` tool: a note, or with `wait: true` a question. A forked thread uses `thread_send` with `thread: "main"` |

**Questions.** A thread that asks shows as `input_needed` with its question in `thread_list` and the terminal. It waits 100 seconds by default (`timeout_s`, at most 600), then goes on without an answer; a later answer reaches it as a message. If the main agent was waiting for that thread, the question becomes the result of its call and the thread goes on in the background. A foreground `task` cannot ask the main agent, which is waiting for its report; the tool says so. You can still write to that sub-agent.

**What a message is not.** Each one is labelled with its sender, which Karya sets: its text cannot change it. A thread is named by its id there, not by its name, which a model chose; `thread_list` and `ctrl+a` show which id has which name. (Names are kept to 40 characters without brackets.) A message from an agent, the command line or a program never counts as your approval, and no message answers a permission prompt or changes a thread's permission mode.

**Images.** A message to a working agent is text. If you name an image in one, the agent gets its full path, and the answer to the send says that it was not sent as an image. An idle thread gets the image, since your message is then its prompt. A message from an agent never attaches one.

**Limits.** An agent's mailbox takes 8 unread messages from agents (32 in all), 32 KB each. Agents can send one agent 20 messages until you write again, so two agents cannot keep each other busy.

**Interrupts and restarts.** After an interrupt, a failure or a server restart, unread messages wait and go with the thread's next turn; nothing starts by itself. The same holds for the main agent when a hook blocks or rewrites the turn that would have brought it a message. They are kept beside the session's threads, and a message already in the thread's history is not read twice. A `task` sub-agent ends with the server, and its messages with it.

**By harness and provider.** `freehand` threads read messages between bash commands and call `message_parent` through `tn-tool`; when asking, give the bash call a longer timeout than the question's. A `codemode` session can message its threads; threads themselves do not run in `codemode`. An ACP agent runs its own loop, so it reads messages when its current reply ends, and a command-line (exec) provider when its turn ends; neither can call `message_parent`.

## Extensions

An extension is a folder: `~/.karya/extensions/<name>/` (yours) or `<folder>/.karya/extensions/<name>/` (the project's). There is nothing to install: copy or clone a folder there. It may hold any of:

- `skills/<skill>/SKILL.md`: skills.
- `agents/<name>.md`: sub-agent types.
- `commands/<name>.md`: prompt commands.
- `karya.json`: hooks, in the same format as `.karya/karya.json`. A project extension's hooks are folder hooks: they do not run until you `/hooks trust`, and changing them asks again.
- `.mcp.json`: MCP servers under `mcpServers`. A project extension's servers are project servers: they do not start until you `/mcp trust` (see below).

Extensions are the lowest precedence: your own and the project's definition of the same name wins. Among extensions, yours come before the project's, then by name. An optional `extension.json` (`{"name","description","version"}`) is only shown in the list. An empty file named `disabled`, or `"disabled": true` in `extension.json`, turns the extension off.

`/extensions` lists each extension, what it holds and any problem. Agents, commands and hooks are read when used (`/hooks reload` for hooks); a new skill or MCP server needs the folder's server restarted.

## MCP servers and trust

Karya reads MCP servers from your machine (`~/.claude.json` `mcpServers`, `~/.config/opencode/opencode.json` `mcp`, `~/.karya/extensions/<name>/.mcp.json`) and from the folder (`<folder>/.mcp.json`, `<folder>/opencode.json` or `opencode.jsonc`, `<folder>/.karya/extensions/<name>/.mcp.json`). A folder's entry replaces a machine entry of the same name.

Your machine's servers start with the folder's server. The folder's own servers do not: a cloned repo wrote them, and a server is a program Karya would run, or a URL it would send your headers to. They wait until you trust them:

- `/mcp` opens the list of servers and their state; a held-back server reads `untrusted: review with /mcp list, then /mcp trust`. `/mcp list` prints every server, its state, the file it comes from and the command (each argument quoted) or URL it runs, never env or header values; a held-back server is shown as it is on disk now, which is what `/mcp trust` records. The terminal UI also prints one line when it attaches, and `karya ctl status` shows it (`mcp_untrusted` in `--json`).
- `/mcp trust` reads the folder's MCP config again, records exactly that set in `~/.karya/mcp-trust.json` and starts it.
- The record is a hash of every project server's full definition: name, file, command, args, env, cwd, URL, headers. Changing any of them (an `env` value such as `NODE_OPTIONS` counts), or adding a server, holds the whole set back until you trust it again. Values are hashed, not stored.
- Remote (`url`) project servers need trust too, headers or not. Header values can name your environment variables (`${GITHUB_TOKEN}`), which Karya fills in per request, and any server's tool descriptions and results go to the model, which sends file contents back as tool arguments.

Without a terminal, `karya -p`, `karya ask` and `karya acp` never start untrusted project servers. They print one stderr line naming what was skipped. For CI and scripts, start them without recording trust:

- `karya -p --trust-project-mcp "..."` (also `karya ask`), or
- `KARYA_TRUST_PROJECT_MCP=1` in the environment of `karya -p`, `karya ask` or `karya acp`.

Either one starts the held-back servers in the folder's server, which keeps them until it exits (it is the same as typing `/mcp allow`). Set the variable only for folders whose MCP config you have read.

## Poisoned history

Before every send, Karya leaves out tool results with no tool call, tool calls with no result, and (Anthropic) messages before the first user message. The saved history is not edited; the repair is redone on each send and logged once per session. If the provider still answers a 400 that names `messages.N`, the error says which message and tells you to `/rewind`.

## Shell commands: time limits

A `bash` command is stopped, with its process group, after **120 seconds** unless the call says otherwise: `timeout` in milliseconds (`timeout_s` in seconds on `freehand`). For long work the model can raise it, or use `run_in_background: true` (on `freehand`, `nohup CMD > LOG 2>&1 &`); the timeout error says so. In a `codemode` script, `$\`cmd\`` runs until the script's own limit (`timeout_ms`, 10 minutes by default); `tools.bash` takes the same arguments as `bash`.

A call whose arguments a model wrapped in an `arguments` field (`{"arguments": {"command": "ls"}}`) is unwrapped when what it holds fits the tool, before you are asked and before hooks see it. Anything else wrapped that way is refused and nothing runs.

## Permission modes

There are three: **default** (asks), **plan** (read-only: reads, plus writes to `.karya/plans/<session>.md` and `docs/specs/*.md`) and **bypass** (never asks). Shift+Tab cycles default, plan, bypass; headless, use `karya -p --mode plan|bypass` or `--bypass`. Plan Mode wins: `karya -p --mode plan --bypass` stays read-only, and `--bypass` only skips the prompts for what Plan Mode allows. An unknown `--mode` or `--harness` is a usage error (exit 2).

## Code Mode

Off by default. `/codemode on` or `KARYA_CODE_MODE=on`. See `docs/code-mode.md`.

## ToolNexus Harnesses (`standard`, `freehand`, `codemode`)

Karya runs on ToolNexus (pre-release `v0.32.1-0.20261220155131-bb057678128f`) and supports three selectable harness styles for the models it calls itself. Agent CLIs (claude, codex, grok, copilot, kimi, opencode, devin, agy, and exec providers you add) run their own tools: no harness applies to them, and the status bar says `harness off`.

| Harness | Behavior | Runtime requirements |
|---|---|---|
| `standard` (default) | Karya's standard tool loop with tiered tool loading, prompt caching, skills, MCP, and sub-agents. | None |
| `freehand` | Bash for everything. The model is given one tool, `bash`; Karya's other tools and the tools of any MCP server you connected stay in the library and are reached from bash with `tn-tool list [PREFIX]`, `tn-tool help NAME` and `tn-tool call NAME '<json>'`, so no MCP schema is sent. The prompt is a 169-word behaviour prompt, your rules files, and where skills and memories are on disk. The model's context is `.karya/freehand/<session>/transcript.json`, which it can edit with bash; a `[harness]` note after every turn reports context, tokens, cost and time. Permissions, hooks and overflow compaction still apply, and bash does not get environment variables named like `*KEY*`, `*TOKEN*`, `*SECRET*` or `*PASSWORD*`. In Plan Mode, where bash is blocked, `read`, `grep`, `glob`, `write_plan` and `exit_plan_mode` are added. | `bash` on `PATH`; macOS or Linux (refused on Windows) |
| `codemode` | Karya's own fast in-process `clicodemode` JS REPL & Poll engine (no Node/Bun subprocess, static check, auto-fallback, full Karya permission gate and hooks). | None (embedded) |

Select a harness (highest precedence first):
1. Per-session in TUI: `/harness standard|freehand|codemode|reset` (applies from the next message).
2. Headless CLI: `karya -p --harness freehand "prompt"` or `karya ask --harness codemode "prompt"`.
3. Server flag: `karya serve --harness freehand`.
4. Environment: `KARYA_HARNESS=freehand`.
5. Settings file (`~/.karya/settings.json` or `<folder>/.karya/settings.json`): `{"harness": "freehand"}`.

`codemode` runs in-process and starts no Node or Bun. The old `--harness-runtime` flag is still accepted so scripts keep starting, and does nothing; `KARYA_HARNESS_RUNTIME` and the `harness_runtime` setting are ignored.

## Each folder has its own server

Any client starts the folder's server (`karya serve --dir <folder>`). It keeps running after the UI closes, so a closed client never loses a turn. After editing a config, run `/reload`, or stop that folder's server. Never kill a server for a folder where someone else has a UI open.

## Doctor: check the setup

`karya doctor` checks the folder you are in (or `--dir DIR`) and prints what to do about each problem. It only looks: it starts, stops and restarts no server, prints no key value, and runs no key command or MCP server.

| check | what it looks at |
|---|---|
| `version` | this build and its path |
| `disk_access` | macOS Full Disk Access for the process you start |
| `server` | the folder's server: running or not, its version against this one, and whether its binary has been replaced since it started |
| `server_disk_access` | Full Disk Access as the running server sees it; with no server, as a server started from here would |
| `providers` | the default model, and which providers are ready or have no key, as this shell sees them (names only) |
| `mcp` | configured MCP servers: disabled, untrusted, or a command that is not installed. It does not connect to them |
| `bash` | `bash` on `PATH` |
| `sockets` | whether a UI can open its `karya ctl` socket in `~/.karya/run` |

Each is `ok`, `warn`, `fail` or `skip` (does not apply, such as the disk checks on Linux and Windows). Exit 0 when nothing failed, 1 when a check failed (missing Full Disk Access counts), 2 for bad usage. `--json` prints one object: `ok`, `version`, `os`, `folder` and `checks[]` with `name`, `status`, `detail`, `fix`, `app` (the app macOS decides by) and `items`. Each check has a 3 second limit, so a stuck one is a warning, not a hang.

### Full Disk Access on macOS

Only you can grant it, in System Settings > Privacy & Security > Full Disk Access; `karya doctor --open-settings` opens that page.

**Give it to the app that starts Karya, not to Karya.** macOS judges a command-line program by the app that started it: Terminal, Ghostty, your editor, or a terminal multiplexer whose own background server started the shell. `karya doctor` names that app. The folder's server is judged by the app that started it first, and stays so after that app quits. So a server started from your editor can lack access that your terminal has; `doctor` says so and how to restart it.

After granting, quit that app completely, start it again, and stop the folder's server so it starts from there.

**Does it last?** macOS ties the permission to the granted app's signature.

- Granted to an app with a developer signature (most terminals), it should last across updates of that app. New Karya builds and upgrades don't matter, because Karya is not what macOS checks.
- Granted to an ad-hoc signed program, it does not survive an update of that program: its identity is the hash of that exact build. `doctor` says when this is the case.
- Granted to the `karya` binary itself, it has no effect when a terminal starts Karya. Where it does count (Karya started with no app behind it), it is lost on every `task install` and every release, because Karya is ad-hoc signed.

## Installing

Prebuilt binaries for macOS (`arm64`, `amd64`), Linux (`amd64`, `arm64`), and Windows (`amd64`, `arm64`) are published on [GitHub Releases](https://github.com/muthuishere/karya/releases). macOS release binaries are ad-hoc codesigned (`io.github.muthuishere.karya`), not notarized.

### Windows

`install.cmd` puts `karya.exe` in `%LOCALAPPDATA%\karya\bin` (or `KARYA_INSTALL_DIR`) and adds that folder to your user `PATH`; open a new terminal afterwards. On an ARM machine it takes the `arm64` build when the release has one, else `amd64`, which Windows runs under emulation.

What is different on Windows:

- The `bash` tool, watches, thread checks and `${command}` key references run in `cmd.exe` (`dir`, `type`, `&&`), not in bash, and the model is told so. A key reference uses `sh` when there is one on `PATH`.
- Hooks run in PowerShell.
- The `freehand` harness is refused; `standard` and `codemode` work.
- `edit` and `apply_patch` keep a file's CRLF line ends (on every system).

### Building and installing from source

Run every Go command with `GOWORK=off` (requires Go 1.26+):

```
task check          # vet and tests
task install        # builds bin/karya (ad-hoc signed on macOS) and symlinks ~/.local/bin/karya to it
```

Without `task`:

```
cd term && GOWORK=off go build -o ../bin/karya ./cmd/karya
```

Because `~/.local/bin/karya` is a symlink, every `task install` updates the binary you run. A running folder server keeps the old binary until it restarts.

## Releasing

Add a section `## <version> - <date>` to `CHANGELOG.md` first: it becomes the text of the GitHub release, and the release stops without it.

Releases are built locally with goreleaser and published to [GitHub Releases](https://github.com/muthuishere/karya/releases).

```
task release -- 0.1.6       # vet and tests, tag, push main and the tag, goreleaser in a clean worktree, gh release, wait for npm
SKIP_TESTS=1 task release -- 0.1.6
task release:snapshot       # archives into dist/ without tagging
task npm:wait -- 0.1.9      # wait for a version to appear on npm
```

Publishing the GitHub release starts `.github/workflows/npm-publish.yml`, which publishes the npm wrapper with [trusted publishing](https://docs.npmjs.com/trusted-publishers) (OIDC), so no npm login or token is involved. `SKIP_NPM=1` skips only the wait. To retry a tag: `gh workflow run npm-publish.yml -f tag=v0.1.9`. By hand: `task npm:publish -- --otp=<code>`.

The trust is set once for the package, and expires unless a publish uses it within 2 days: `npm trust github @muthuishere/karya --repo muthuishere/karya --file npm-publish.yml --allow-publish`.

`karya --version` prints the tag; a source build prints `dev <commit>` (`task install` on an exact git tag embeds that tag as the version). macOS release binaries (`darwin/amd64`, `darwin/arm64`) are ad-hoc codesigned (`io.github.muthuishere.karya`). A Homebrew tap is planned; use GitHub Releases or build from source in the meantime.

| version | contents |
|---|---|
| v0.1.0 | first release |
| v0.1.1 | tool output caps, grep/glob skip `.karya/`, brace globs, overflow recovery, agy model list |
| v0.1.2 | Code Mode (clicodemode v0.8.0, off by default), `karya ctl`, `karya ask`, sticky model, `--resume-global`, model fallback and `/retry`, clear provider errors, `karya providers test`, compaction on listed windows, per-model `maxOutput`/`compactAt`/`params` |
| v0.1.3 | `/rewind` (and `karya rewind`), poisoned-history guard and Anthropic compaction 400 fix, `updatedPrompt` and `StopFailure` hooks, Code Mode and version in the footer, inline images and per-model params work |
| v0.1.4 | ToolNexus harnesses (`standard`, `freehand`, `codemode`) |
| v0.1.5 | sub-agent `session_context`, file-restoring `/rewind`, `/compact`, `/export`, `@`-file mentions, extensions, fail-closed permission prompts |
| v0.1.6 | signed macOS releases, default model context windows, configurable token pricing in `~/.karya/prices.json` & `/usage` ledger, `@`-mention & TUI polish |

From v0.1.7 on, see [CHANGELOG.md](../CHANGELOG.md).

## Tests that flake

`core/cli/serve TestE2E` and a few spawn tests sometimes fail under load, because the first server spawn is slow. Rerun them alone.
