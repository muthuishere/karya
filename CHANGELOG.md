# Changelog

What changed for people who use Karya, newest first. Each GitHub release shows its section of this file.

## 0.2.2 - 2027-01-02

### Changed

- The default theme is `mono`: greys only. The orange one is `karya` in `/theme`. A theme you picked before stays.

### Fixed

- `karya providers test` works for a local provider with `noKey: true`. It failed with "no API key", although sessions worked (#19).
- An open terminal shows the next answer after Karya's server restarts. It stayed on "Working..." and the answer never appeared.
- With two terminals in one session, each knows its own prompts again. One could take the other's prompt for its own and leave it out.

## 0.2.1 - 2027-01-02

### Cheaper

- **Claude models on OpenRouter cost less.** Karya now reuses its prompt between sessions and folders, and each step of a turn reuses the steps before it. In our test (4 small coding tasks, 3 runs each, Claude Sonnet 5.6) the standard harness went from $0.43 to $0.24.

### New

- `karya init` looks at what this machine has (agent CLIs, keys by name, local models, MCP servers, skills), writes a default model into `~/.karya/karya.json` when you have none, and imports Codex MCP servers, Claude Code and opencode agents and commands, and unread skills. It asks first and copies no literal key.
- A new logo, in the terminal and on the site, and a default theme in its orange. `/theme` still has the old teal, now called `calm`.

- The default Anthropic model is Claude Sonnet 5.6.
- The system prompt settings (`KARYA_SYSTEM_PROMPT`, `KARYA_APPEND_SYSTEM_PROMPT`) are now in the docs.

### Fixed

- `/models` opens at once. The list is updated once a day in the background, and an agent that fails or lists nothing is not started again each time. "Reload models" asks every provider now.
- Permission questions are plain text (`Allow bash? ls -la`), not JSON, and show more of a long command.
- Git no longer lists Karya's own files in `.karya/`. Files you share there still show.
- A permission question from an agent CLI that nobody answers closes after 30 minutes and says so (#15).
- A sub-agent's wrapped tool call is no longer checked against the main agent's tools (#17).

### Codemode is faster

- The model now sees the whole result of a script. Karya cut it at about 2,000 characters, because it took the result for one long line, so the model read the same files again.
- Scripts may use the argument names other agents use (`file_path`, `old_string`, `new_string`, `replace_all`), as direct calls already could. Before, the whole script was refused.
- A backslash in a `$` command reaches the shell as written, so `\n` in a `printf` and `\b` in a regular expression work.

## 0.2.0 - 2027-01-01

### Claude Code, Codex and other agent CLIs

- **Current models.** Karya started Claude Code and Codex through packages that were renamed, so it offered old models. It now uses the current ones: Claude Code lists Opus 5.6, Fable 5.2, Sonnet 5.6, Haiku 5.5 and the earlier ones, and Codex its newest models. `npx` fetches them; an adapter installed on your machine is used only when `npx` is missing.
- `/models` shows each agent's own model names, in the agent's order.
- Bypass mode works with the current Codex adapter.
- The bar always names the harness: `harness standard`, `harness freehand` or `harness codemode`. It says `harness off (claude's own tools)` when an agent CLI runs the session. `freehand` and `codemode` apply only to models that Karya calls itself; before, the bar could show one that was not in use.
- When Anthropic rejects your key, the message says how to use your installed Claude Code.

### npm

- `npm install -g @muthuishere/karya`. The package has no install script, which npm 12, pnpm and bun do not run: the first start downloads the release and checks its SHA-256.
- It also works when the package folder is not writable (`sudo npm install -g`): the binary then goes to your user cache folder.

### Continue and resume

- New: `karya continue` (the same as `karya -c`), `karya continue "<prompt>"`, and `karya resume [ID]` (without an ID it opens the session picker).
- `-c`, `--resume ID` and `/resume ID` show the session's last messages as the UI starts, also after the server restarted, and `karya ctl status` reports the session (#18).
- An unknown session id is an error at start. With no earlier session, `-c` says so and starts a new one.
- A word after `karya` that is not a command is now an error; before, it was ignored and a new session started.

### Threads run by agent CLIs

- A failed or cancelled turn of a thread that an ACP agent runs is saved in the thread, like the main session's: the text so far, the tool calls and the reason (#14).

## 0.1.10 - 2026-12-29

### External agents over ACP (opencode, claude, codex, ...)

- **Security: an ACP agent running a thread now follows the thread's permissions.** Before, every permission it asked for was allowed, in any mode. A foreground thread now asks you; a background one is refused what needs asking, unless you use bypass mode.
- A turn that fails or is cancelled is saved: your prompt, the text so far, the tool calls and the reason. The next prompt, to any model, sees it.
- After a failure the agent is replaced, so the next prompt no longer ends in "Session already has an active ACP prompt".
- An agent that goes quiet is pointed out after 2 minutes. It is not stopped.
- An agent ends with its whole process tree when its session or the server ends, even a killed server (#13).

### Usage

- Failed model calls are written to the ledger with `"ok": false` and shown apart in `/usage`.
- Prompts sent to ACP agents are written with unknown tokens, and `/usage` says "unknown" instead of 0.

### Tools

- `bash` runs for 120 seconds by default (was 60). The limit, and how to run longer or in the background, is in the tool's description and in the timeout error. In Code Mode, `$` follows the script's own limit.
- A call whose arguments a model wrapped in an `arguments` field is unwrapped before you are asked, when it fits the tool. Anything else is refused with an explanation.
- When a reply is cut off in the middle of a tool call, the model is told so, instead of only "not valid JSON".

## 0.1.9 - 2026-12-21

**Update if you use images or Windows.** In v0.1.8, any prompt with an image failed on Anthropic models with the default harness. On Windows, hooks that should block a command did not.

**After updating, close and reopen every open Karya window** (`karya -c` continues the session). A v0.1.8 window cannot tell the new server which images you named, so they are left out with a notice.

### Images
- Images reach Anthropic models on the standard harness.
- A pasted image shows as a short token, and the prompt stays editable. `@shot.png` sends the picture.
- Only images you name are sent. A path in a reminder, a hook, or a message from another agent no longer attaches a file. When an image is left out, Karya says so.
- Compaction counts an image as about 1,600 tokens, not as its base64 text, and says when one goes.

### Sub-agents and threads
- Write to a working thread or sub-agent: in its view, with `/tell <agent> <message>`, or with `karya thread send`. It reads the message before its next model call.
- Threads and background sub-agents can write to their parent, or ask a question and wait for the answer.
- Threads have `session_context`, to look things up in the parent session.
- A sub-agent works up to 25 rounds (it was 6) and always hands back a report or its notes. `max_turns` per agent type and `KARYA_SUBAGENT_MAX_TURNS` change the limit.
- A thread's token budget now really stops it.

### Compaction, usage and the log
- A summary that was cut off is never saved, and a compaction inside a long turn runs only when it frees at least a tenth of the context.
- `/usage` counts sub-agents, threads and compaction, by role. ACP and exec agents make their own calls, which Karya does not see.
- `karya usage clean` lists rows that Karya's own tests wrote into your ledger; `--apply` removes them after a backup. You only need it if you ran the tests from source.
- The server log says why a provider refused a request, without repeating your prompt.

### New: `karya doctor`
- Checks the setup: macOS Full Disk Access, server version, keys, MCP servers, bash and sockets. `--open-settings` opens the macOS permission page.

### Windows
- A native `arm64` build.
- Hooks that exit with 2 block the call. Quoted paths work in commands. Files with CRLF line ends can be edited. Pastes no longer carry stray NUL bytes.
- Commands share one hidden console, where each used to open a new one.
- An install line for PowerShell, in the README.
- Tested in a Windows 11 ARM64 VM. The `amd64` build was tested only under emulation, not on a real x64 PC. Freehand still needs macOS or Linux.

### `karya ctl` and the terminal
- `wait` answers in a few milliseconds, and one hung window no longer holds up `list`.
- One cursor in the prompt: your terminal's own, with its shape and blinking.
- `edit` and `apply_patch` keep CRLF line ends on every system.

### Known
- Not on npm yet. Use the installers in the README.
- ACP agents started through `npx` can keep running after the server ends (#13).
- Scripts that read `--output-format stream-json` can now see `thread_status` lines.

## 0.1.8 - 2026-12-20

- MCP servers and hooks that come with a project start only after you trust them (`/mcp trust`, `/hooks trust`).
- `freehand` reaches Karya's other tools and MCP servers from bash with `tn-tool`, so no MCP schema is sent to the model.
- `standard` keeps its core tools when a large MCP server is connected.
- `/context` shows where the context goes, and usage reports what the provider billed.
- Threads refuse the `codemode` harness instead of quietly running another one.
- The documentation site: https://muthuishere.github.io/karya/

## 0.1.7 - 2026-12-20

First public release. Earlier versions are listed in [docs/usage.md](docs/usage.md#releasing).
