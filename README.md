<h1><picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/logo-dark.svg"><img src="docs/images/logo-light.svg" alt="Karya" height="90"></picture></h1>

**A coding agent with a configurable harness.**

Karya is a coding agent for your terminal. It reads your code, runs commands and edits files. Use the agent CLI you already pay for, an API key, or a free local model.

![Karya finds and fixes a failing test. It asks before it runs a command.](docs/images/demo.gif)

## Install

macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/muthuishere/karya/main/install.sh | sh
```

Any system, with npm:

```sh
npm install -g @muthuishere/karya
```

[Windows without npm, and other ways](docs/reference.md#more-ways-to-install)

## Start

Go to your project and pick one:

```sh
karya --model codex/default        # an agent CLI you are signed in to
karya connect openai               # or an API key, then run: karya
karya --model ollama/qwen3:30b     # or a local model, no key
```

Then type what you want, for example: `fix the failing test`. Karya asks before it changes anything.

## Everyday use

| You want to | Do this |
|---|---|
| go on where you stopped | `karya continue` |
| open an older session | `karya resume` |
| change the model | `/models` |
| plan first, without edits | `shift+tab` until the bar says Plan |
| undo the last prompt and its file edits | `/rewind` |
| see tokens and cost | `/usage` |
| ask once from a script | `karya -p "explain this repository"` |
| see every command | `/` |

You can close the terminal while Karya works. It keeps going, and `karya continue` brings you back.

## What it works with

- **Agent CLIs:** Claude Code, Codex, Grok, Copilot, Kimi, OpenCode, Devin and agy. Install and sign in to the CLI first.
- **API keys:** Anthropic, OpenAI, Google, OpenRouter and more. `karya connect` lists them.
- **Local models:** Ollama and LM Studio.

## Fast start, small prompts, three ways to work

Karya starts in under half a second and sends the model little. You choose how the model works with `/harness`:

| Mode | What the model gets | First request |
|---|---|---|
| `standard` (default) | Karya's tools, your skills and MCP servers | about 15 KB |
| `freehand` | only `bash` (macOS and Linux) | about 2 KB |
| `codemode` | JavaScript that calls the tools | about 13 KB |

Measured with Karya 0.2.0 on an Apple M5 Pro, in a small project with no skills or MCP servers. Yours grows with your rules and skills. The modes work with API and local models; an agent CLI uses its own tools.

## It fits your setup

Nothing to move or rewrite. Karya uses what you already have:

- **Your models:** switch any time with `/models`, even in the middle of a session.
- **Your rules:** `AGENTS.md` and `CLAUDE.md`.
- **Your skills:** from `.agents`, `.claude` or `.opencode` (the first one that has skills).
- **Your MCP servers:** from Claude Code and OpenCode configs, and `.mcp.json` once you trust the project.
- **Your past sessions:** `karya --resume-global` brings in work from Claude Code, Codex, Copilot, Devin and OpenCode. It needs the `crossmem` CLI.

An agent CLI such as Codex keeps using its own tools and settings.

## Built with

- **[ToolNexus](https://github.com/muthuishere/toolnexus)**: the open-source agent SDK inside Karya. It runs the models, tools, skills and MCP servers. [Docs](https://muthuishere.github.io/toolnexus/)
- **Works better with [Klark](https://github.com/muthuishere/klark)**: a terminal for coding agents. It shows which Karya is working and which is done, and can show it in your browser or on your phone. [Docs](https://muthuishere.github.io/klark/)
- **No terminal at all? Use [Askx](https://github.com/muthuishere/askx)**: one call in, one result out, for scripts, cron and CI, with a budget and a record of each call. [Docs](https://muthuishere.github.io/askx/)

## What it is not

- **Not a model.** You bring your own.
- **Not a web or desktop app.** For a browser or your phone, run Karya in [Klark](https://github.com/muthuishere/klark).

Karya is young and changes fast. Something wrong? Run `karya doctor`, then see [Help](docs/help.md).

## Learn more

- **[Help](docs/help.md): common problems and how to fix them**
- [Using Karya](docs/usage.md): every command and setting
- [Reference](docs/reference.md): harnesses, requirements, features, building from source
- [Changelog](CHANGELOG.md)

MIT licensed.
