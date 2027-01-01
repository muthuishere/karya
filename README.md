# Karya

Karya is an open-source coding agent for your terminal, in one Go binary: it reads your code, runs commands and edits files with the model you pick.

<!-- Screenshots: when the three files exist in docs/images/, take these lines out of this comment.
![Karya's terminal UI in a project folder: a turn with its tool calls, the input box, and the status line with the permission mode, model and folder.](docs/images/ui.png)
![The model picker opened with /models, listing models from several providers with a search line.](docs/images/models.png)
![Karya in coordinator mode: the main thread hands parts of a task to several threads and shows what each one is doing.](docs/images/team.png)
-->

## Install

macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/muthuishere/karya/main/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/muthuishere/karya/main/install.cmd -OutFile install.cmd; .\install.cmd
```

npm:

```sh
npm install -g @muthuishere/karya
```

## Quick start

In your project folder:

```sh
karya connect anthropic               # asks for your API key; other providers work too
karya                                 # the terminal UI for this folder
karya -p "explain this repository"    # or one prompt, printed
```

No API key? With [Ollama](https://ollama.com) running, skip the first line and start with `karya --model ollama/qwen3:30b`.

## Why another coding agent?

<!-- Draft reason: the owner has not agreed to this wording yet. -->

Claude Code, Codex, OpenCode, Pi and T3 Code are good tools, and several of them let you change how the model works as well as which model it is: its tools, its prompt, its extensions. Karya makes one part of that a plain setting. Three harnesses come built in, and you switch between them in a session with `/harness`:

- `standard`: Karya's own tools, skills, MCP servers and sub-agents.
- `freehand`: just `bash`.
- `codemode`: the model writes JavaScript that calls the tools.

The session, the permissions and the hooks stay the same. You can also put a team of agents on a task: with `/coordinator on` the main thread plans and hands the work to threads.

Karya is the agent; [Klark](https://github.com/muthuishere/klark) is the screen and the sharing.

We have not measured whether this makes Karya better or faster than the others. Try it on your own code.

Use something else if:

- you work mostly with one vendor's models and want that vendor's own agent: [Claude Code](https://code.claude.com/docs/en/cli-reference) or [Codex](https://learn.chatgpt.com/docs/config-file/config-reference);
- you want to shape the agent yourself with extensions: [Pi](https://github.com/badlogic/pi-mono/tree/main/packages/coding-agent);
- you want a graphical app over Claude Code or Codex: [T3 Code](https://github.com/pingdotgg/t3code) or [Klark](https://github.com/muthuishere/klark);
- you want an open-source agent with your own custom agents and a code mode: [OpenCode](https://opencode.ai/docs/agents/);
- you need a long-settled tool: Karya is young and changes fast.

## In a browser or on your phone

Karya is a terminal agent. Want it in a browser or on your phone? Run it in [Klark](https://github.com/muthuishere/klark) and share the pane. Karya has no web UI, and none is planned.

```sh
curl -fsSL https://raw.githubusercontent.com/muthuishere/klark/master/install.sh | sh   # macOS, Linux
npm i -g @muthuishere/klark                                                             # or npm, also on Windows
```

What you get is Karya's terminal, shown through a Klark hub (`klark hub serve`), which you need for this. For an agent it does not know, the hub opens the pane as a chat built from the screen; the terminal icon shows the live terminal. [Klark's guide](https://muthuishere.github.io/klark/hub/anywhere/) has the steps for reaching the hub from your phone. Whoever signs in to the hub can type to your agents. We have not tested Karya through a Klark link.

## Which harness works where

| What runs the session | `standard` | `freehand` | `codemode` |
|---|---|---|---|
| Models Karya calls itself (API providers, Ollama, LM Studio) | yes | yes (macOS and Linux) | yes |
| Agent CLIs: `claude`, `codex`, `grok`, `copilot`, `kimi`, `opencode`, `devin`, `agy`. They run their own tools, and the bar says `harness off` | no | no | no |

An exec provider you add yourself is an agent CLI in this table. Coordinator mode needs a model Karya calls itself, and uses `standard`.

## How it runs

- `karya` opens the terminal UI for the current folder.
- `karya -p "…"` or `karya ask "…"` runs one prompt and prints the result.
- `karya connect` configures a provider key.

Each folder gets its own background server (`karya serve`), started automatically by any client and running as a separate process. Closing or crashing the terminal never drops a running turn.

## Requirements

- **OS:** macOS (`arm64`, `amd64` — release binaries are ad-hoc signed, not notarized), Linux (`amd64`, `arm64`), or Windows (`amd64`, `arm64`).
- **Model access (either works):**
  - **Local, no API key:** [Ollama](https://ollama.com) or [LM Studio](https://lmstudio.ai) running locally.
  - **API provider:** an API key for Anthropic, OpenAI, Google, OpenRouter, or another supported provider. Keys are stored as references (`env:NAME` or `sec:NAME`); literal keys in config files are refused.
  - **Existing agent CLI:** Claude Code, Codex, Grok, Copilot, Kimi, OpenCode, Devin or agy, or a custom CLI via ACP or the exec-provider protocol.
- **Caveats:**
  - macOS is the primary tested platform; Linux and Windows see less daily testing. The end-to-end tests run on Windows 11 too, except those of the `freehand` harness.
  - The `freehand` harness requires `bash` on `PATH` and macOS or Linux (it is refused on Windows).
  - Cross-agent session import (`--resume-global`) requires `crossmem` on `PATH`.
  - Building from source requires Go 1.26+.

## More ways to install

The three commands are [above](#install).

On macOS and Linux, `install.sh` installs the latest release (verified with SHA-256) to `~/.local/bin/karya`. Set `KARYA_VERSION` or `KARYA_INSTALL_DIR` to override.

### Windows (Command Prompt)

```cmd
curl -fsSL https://raw.githubusercontent.com/muthuishere/karya/main/install.cmd -o install.cmd && install.cmd
```

Downloads the latest release for your machine (`arm64` or `amd64`), verifies SHA-256, installs to `%LOCALAPPDATA%\karya\bin\karya.exe`, and adds it to your user `PATH`.

### npm

The first time you run `karya`, it downloads the release for your machine and verifies its SHA-256.

### Agent skill

Install the Karya skill for coding agents:

```sh
npx skills add muthuishere/karya
```

### GitHub Releases

Download the archive for your OS and architecture from [GitHub Releases](https://github.com/muthuishere/karya/releases) (`tar.gz` on macOS/Linux, `zip` on Windows), verify against `checksums.txt`, and place `karya` on your `PATH`.

### Build from source

Run Go commands with `GOWORK=off` (or use `task install` if [Task](https://taskfile.dev) is installed):

```bash
git clone https://github.com/muthuishere/karya.git
cd karya
cd term && GOWORK=off go build -o ../bin/karya ./cmd/karya
```

## More commands

```bash
# Option A: configure an API provider key (writes an env:/sec: reference, never a literal secret)
karya connect              # lists providers, ready or not
karya connect anthropic    # adds a key

# Option B: use a local Ollama model with no API key
karya --model ollama/qwen3:30b

# Interactive terminal UI
karya

# Go on with this folder's last session, or pick an older one
karya continue
karya resume

# One-shot prompt (text or JSON)
karya -p "explain the changes in this repository"
karya ask --json "summarize the failing tests" | jq -r .final_output
```

## Features

### Three harnesses (`standard`, `freehand`, `codemode`)

Switch harnesses per session (`/harness standard|freehand|codemode|reset`), per CLI call (`--harness`), via `KARYA_HARNESS`, or in settings:

- **`standard` (default):** tiered tool loading, prompt caching, skills, MCP servers, and sub-agents (`task` tool with read-only `session_context`).
- **`freehand`:** a short prompt and one tool, `bash`. Karya's other tools and connected MCP tools are reached from bash with `tn-tool list|help|call`, so no MCP schema is sent; the model edits its own context file (`transcript.json`).
- **`codemode`:** embedded in-process JavaScript REPL & Poll engine (no Node/Bun subprocess) with static checks, auto-fallback, and full permission/hook enforcement.

### Coordinator mode

`/coordinator on` makes the main thread plan and delegate while persistent threads do the work. The coordinator has only the thread tools; its threads keep their normal tools and permissions. Off by default. See [Coordinator mode](docs/usage.md#coordinator-mode-multi-agent).

### Session control & editing

- **File-restoring `/rewind` (and `karya rewind`):** rolls back the last `N` prompts, puts the dropped prompt back in the input box, and restores files changed by `edit`, `write`, `apply_patch`, or `notebook_edit` from `.karya/file-history/` without requiring Git.
- **`/compact`:** shrinks context on demand (with optional instructions) while keeping the full log on disk.
- **`/export` (and `karya export`):** saves a session transcript to Markdown.
- **`@`-file mentions:** type `@` in the input box to fuzzy-pick tracked/unignored files from the workspace.
- **Model fallback:** optional automatic failover across models on credit, auth, rate-limit, overload, network, or stuck-loop errors.

### Usage ledger & configurable pricing

Run `/usage` in the terminal to inspect session token usage and estimated costs. Karya ships default rates and merges overrides from `~/.karya/prices.json` (USD per 1M tokens, with wildcard model matching and `na: true` for local or subscription models).

### Extensions, hooks & scripting

- **Extensions:** drop a folder into `~/.karya/extensions/<name>/` or `<folder>/.karya/extensions/<name>/` containing `skills/`, `agents/`, `commands/`, `karya.json` (hooks), or `.mcp.json` (MCP servers). Inspect with `/extensions`.
- **Hooks:** lifecycle hooks across all three harnesses (`PreToolUse`, `PostToolUse`, `UserPromptSubmit`, `Notification`, `PreCompact`, `StopFailure`, and more). Project hooks require explicit `/hooks trust`.
- **Project MCP servers:** servers from a folder's `.mcp.json`, `opencode.json` or project extensions start only after `/mcp trust` (headless: `--trust-project-mcp` or `KARYA_TRUST_PROJECT_MCP=1`). Your own servers (`~/.claude.json`, `~/.config/opencode`) start as before.
- **Scriptable UI & wire protocol:** drive a running terminal with `karya ctl` or integrate directly over the local NDJSON protocol.

## Repository layout

| Path | Description |
|---|---|
| `core/` | Background server, wire protocol, providers, keys, pricing, tools, hooks, and harnesses |
| `term/` | Bubble Tea terminal UI, `karya` binary (`term/cmd/karya`), `karya ctl`, and end-to-end tests |
| `docs/` | Usage guide, Code Mode, `karya ctl`, exec providers, and design docs |
| `site/` | Documentation and landing site (Astro) |

## Documentation

- [Changelog](CHANGELOG.md) — what changed in each version
- [Using Karya](docs/usage.md) — commands, models, harnesses, `/usage` & `prices.json`, rewind, compact, export, extensions, hooks, install, and release
- [Code Mode](docs/code-mode.md) — in-process JS scripting harness
- [Controlling the UI](docs/ctl.md) — driving a running terminal from scripts and tests
- [Exec Providers](docs/exec-provider.md) — integrating custom CLIs and ACP agents
- [Wire Protocol](core/wire/PROTOCOL.md) — NDJSON server/client protocol
