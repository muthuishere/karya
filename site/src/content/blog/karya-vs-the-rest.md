---
title: "Karya next to OpenCode, Codex and Claude Code: where it is better, where it is not"
summary: "An honest comparison, written by the person who builds Karya, checked against the v0.1.7 code."
date: 2026-12-20
---

I build Karya, so read this knowing I am biased. I have tried to say only what I can check in Karya's own code, and to be blunt about the weak spots. I do not list other tools' features here; they change fast, and you should check them yourself.

## Why Karya exists

I wanted a coding agent that:

- keeps running when the terminal closes,
- works with any model, including the agent CLIs I already use,
- never needs a secret written in a config file,
- lets me choose how the model works, not just which model,
- can be driven from a script as easily as from a keyboard.

Karya is my answer to that list. It is a runtime first and a terminal UI second.

## Where Karya is better

**The server outlives the client.** Each folder has its own background server. Close the terminal, lose the SSH connection or crash the UI, and the turn continues. Reopen and the session is there. This is the design, not a feature added later.

**The harness is configurable.** Three harnesses ship: `standard` (tiered tool loading, prompt caching, skills, MCP, sub-agents), `freehand` (a one-paragraph prompt with only `bash` and `history`, plus your MCP tools) and `codemode` (the model writes JavaScript against Karya's tools in an embedded, in-process REPL). Switch per session with `/harness`, per call with `--harness`, through `KARYA_HARNESS`, or in `settings.json`. Permissions and hooks apply on all three. See [Harnesses](../../harnesses/).

**One wire protocol for every client.** The terminal, `karya -p` and `karya ask --json` all talk to the same server through one documented NDJSON protocol. Scripting is a normal use: `karya ctl` drives a running UI over its own local socket, and Karya's own end-to-end tests do it.

**Models are not locked in.** API providers, local models with no key (Ollama, LM Studio), ACP agents, and a small exec adapter for anything else. A session can change model in the middle, and an opt-in fallback list switches automatically on credit, auth, rate-limit, overload, network or stuck-loop errors.

**Keys are references.** Config accepts `env:NAME`, `sec:NAME`, `dotenv:NAME` or a `${command}`. A literal key is refused.

**A cloned repo cannot run code on you.** Exec providers and ACP commands are accepted only in your machine config. A project's `.karya/karya.json` can turn Code Mode off but never on, and project hooks do not run until you `/hooks trust`.

**Recovery is built in.** Before every send, Karya leaves orphaned tool calls and results out of the history. `/rewind` goes back to an earlier prompt and restores files edited by Karya's file tools without needing Git, `/compact` shrinks context on demand, and the log on disk keeps every message.

**Cost is visible.** Every model call lands in a local usage ledger with token counts only. `/usage` prices it from shipped defaults merged with your `~/.karya/prices.json`, and says `unknown` rather than inventing `$0`.

## Where Karya is worse

- **It is young.** The first release was v0.1.0 and the current one is v0.1.7. Expect rough edges and fast changes. It has tests, but far fewer users than the established tools, so fewer bugs have been found by other people.
- **No Homebrew tap.** Install scripts for macOS, Linux and Windows, an npm wrapper and release archives exist, but there is no Homebrew formula yet.
- **macOS is the tested platform.** Linux and Windows release builds exist and `task check` vets the core for both, but they see less daily testing than macOS. The macOS binaries are ad-hoc codesigned, not notarized.
- **ACP agents keep their own loop.** When Codex, OpenCode or another agent runs through Karya over ACP, it brings its own tools: Karya's harness choice and Code Mode do not apply, and `/compact` and `/rewind` refuse because the agent owns its history. Its permission requests do come to Karya's prompt.
- **No subscription login of its own.** Karya does not sign in to a vendor subscription. Bring an API key, or drive an agent CLI you are already signed in to over ACP. Your accounts, your terms: check the terms of whatever you connect.
- **Only two permission modes.** Default (asks) and bypass (never asks). There is a read-only Plan Mode, but no accept-edits mode.
- **No editor plugin.** Karya is a terminal tool. `karya acp` lets an editor that speaks ACP use it, but there is no IDE extension.
- **Smaller ecosystem.** No plugin marketplace, and fewer examples and community answers. Extensions are plain folders you copy in.
- **Some of the repo's docs are design, not shipped.** The design and spec documents in the repository describe plans as well as what exists; the docs published on this site describe what exists.

## When you should use something else

If you want the most polished experience today, a large community, an editor extension or a vendor's own subscription, use that vendor's own agent. Karya is for people who want control of the model, the keys, the harness and the server, and who accept a young tool to get it.

## What Karya is for

Karya is meant to be the part of an agent that should not depend on a vendor: the session store, the tools, the permissions, the harness and the wire protocol. The model on the other end can change. I want that part to be small, inspectable and scriptable.

If I got something here wrong, [open an issue](https://github.com/muthuishere/karya/issues).
