# Karya

Karya is an open-source coding agent for your terminal, in one Go binary: it reads your code, runs commands and edits files with the model you pick.

<!-- Screenshots: when both files exist in docs/images/, take these lines out of this comment.
![Karya's terminal UI in a project folder: a turn with its tool calls, the input box, and the status line with the permission mode, model and folder.](docs/images/ui.png)
![The model picker opened with /models, listing models from several providers with a search line.](docs/images/models.png)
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

## What Karya is, and what it is not

**Karya is:**

- **an agent for your terminal.** It reads your code, runs commands and edits files, and asks before it changes anything unless you tell it not to.
- **an agent where you choose how the model works, not only which model.** `/harness` switches between `standard` (Karya's tools, skills, MCP, sub-agents), `freehand` (just `bash`) and `codemode` (the model writes JavaScript that calls the tools).
- **a server per folder.** Close the terminal and the running turn goes on; `karya continue` brings the conversation back.
- **one place for the agents you already have.** Claude Code, Codex, Grok, Copilot and others can run a session in the same terminal.

**Karya is not:**

- **a model.** You bring an API key, a local model, or an agent CLI you are signed in to.
- **a web or desktop app.** For a browser or phone, [use Klark](#in-a-browser-or-on-your-phone).
- **a harness for other agents.** When Claude Code or Codex runs the session it uses its own tools and loop, so `freehand` and `codemode` do not apply. The bar says `harness off`.
- **proven to be faster or better.** We have not measured that against other agents. Karya is young and changes fast.

If you want one vendor's own agent, use Claude Code or Codex. If you want a graphical app over them, look at [T3 Code](https://github.com/pingdotgg/t3code) or [Klark](https://github.com/muthuishere/klark). [OpenCode](https://opencode.ai) and [Pi](https://github.com/badlogic/pi-mono/tree/main/packages/coding-agent) are good open-source terminal agents too.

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

An exec provider you add yourself is an agent CLI in this table.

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
