---
title: "Pick the harness, not just the model."
summary: "Karya: one Go binary, a server per folder, and three ways for the model to work."
date: 2026-12-20
---

*Update, 2027-01-01: this post was written at v0.1.8. Two things in it no longer hold. Other agents also let you change parts of how the model works (tools, system prompt, code mode), so read "not something I get to pick" as my wish for a ready-made switch, not as a fact about them. And sub-agents, threads and compaction are now in the usage ledger.*

I use coding agents every day. Claude Code, Codex, OpenCode.

I keep switching models. That part is easy now. A new model comes out, you change one line, you try it.

But how the model works is not something I get to pick. Which tools it sees. How long the prompt is. Whether it writes code to call tools or calls them one by one. That is the harness, and it ships with the agent.

So why should the model be a setting, but the harness is not?

That question is where Karya started.

## The problem

A few things kept annoying me.

1. **The turn lives in the terminal.** Close the tab, lose the SSH connection, crash the UI, and a long running turn is gone.
2. **The harness is fixed.** A strong model with a small prompt and one shell tool can do a lot. A smaller model needs more structure. Same agent, one way of working.
3. **Keys end up in config files.** Some JSON somewhere with a real API key in it.
4. **Scripting is an afterthought.** I want to drive the agent from a script or from another agent, the same way I drive it from the keyboard.
5. **I can't see the cost.** Tokens go somewhere. I want to know where, per folder, per day.

None of this is a model problem. It is the part around the model.

## What Karya is

Karya is a coding agent runtime. One Go binary, `karya`.

```sh
karya                      # terminal UI for this folder
karya -p "run the tests"   # one prompt, print the answer
karya ask --json "..."     # same, one JSON object back
karya connect              # add a provider key
```

It is a runtime first and a terminal UI second.

## One server per folder

Each folder gets its own background server, `karya serve`. Any client starts it automatically. It runs as a separate process.

![Two folders, each with its own karya serve. In the first, the terminal is closed and the turn keeps going. Both servers use the model you pick.](pick-the-harness/diagrams/01-server-sketch.png)

The terminal is just a client. Close it and the turn keeps going. Open it again and the session is there.

**The server outlives the client.**

This is the design, not a feature added later. The terminal UI, `karya -p` and `karya ask --json` all talk to the same server through one documented NDJSON protocol.

## The harness is a setting

Three harnesses ship.

![What the model sees in each harness. standard: 8 core tools, the rest with tool_search. freehand: bash, the rest with tn-tool. codemode: REPL and Poll, the rest with a script.](pick-the-harness/diagrams/02-harnesses-sketch.png)

**standard** is the default. Karya's full tool loop: tiered tool loading, prompt caching, skills, MCP servers, sub-agents, memory, Plan Mode. Eight core tools (`bash`, `read`, `edit`, `write`, `grep`, `glob`, `skill`, `skill_search`) always go in full. The rest load in tiers, and the model finds them with `tool_search`.

**freehand** is bash for everything. One tool, `bash`. Nothing else goes in the request.

MCP servers and Karya's other tools stay connected in the background. When the model needs one, it asks from bash:

```sh
tn-tool list
tn-tool help NAME
tn-tool call NAME '<json>'
```

Context is a file, `transcript.json`, written after every turn. The model can edit it with bash, and its version is what gets sent next.

Why this matters: I had an MCP server with 207 tools connected. The old freehand sent every schema, and "what is 1 + 1" cost 328,941 tokens. With tn-tool it is 4,400.

**codemode** is in-process JavaScript. The model sees `REPL` and `Poll` instead of the full tool list, and writes a short script that calls the tools as functions.

```js
const hits = await tools.grep({pattern: "func ParseHarness", path: "core"});
const log = await $`git log -n 5 --oneline`;
const src = await tools.read({path: "core/server/harness.go"});
const test = await $`cd core && go test ./server/...`;
```

The engine is embedded. No Node, no Bun. The script is checked against each tool's schema before anything runs, so a failed check fires no tools. If a model keeps failing at it, three times in a row by default, the session falls back to normal tools mid-turn and says so.

Switching is one line wherever you are:

```sh
/harness freehand                                   # in the terminal UI, from the next message
karya -p --harness freehand "run the tests and fix what fails"
karya ask --json --harness codemode "list the TODOs in core/" | jq -r .final_output
export KARYA_HARNESS=codemode                       # read when the folder's server starts
```

Or set `"harness"` in `~/.karya/settings.json` or the folder's `.karya/settings.json`.

Permissions and hooks apply on all three. In codemode they apply to every call a script makes.

Which one? I don't think there is one answer. Standard for day to day work and long sessions with sub-agents. Freehand when the model is strong and you want it out of the way. Codemode when a task is many small tool calls that are easier to write as one script.

**Same model. Different way of working. Your choice.**

## Any model, no keys in files

API providers. Local models with no key at all, Ollama or LM Studio. Agent CLIs you already use, Codex, OpenCode, Devin, over ACP or a small exec adapter.

A session can change model in the middle. There is an opt-in fallback list that switches on credit, auth, rate limit, overload, network or stuck-loop errors.

Keys are references, never values:

```json
"key": "env:ANTHROPIC_API_KEY"
```

`env:`, `sec:`, `dotenv:` or a command. A literal key in a config file is refused.

A cloned repo gets less say than you. Exec providers and ACP commands are accepted only in your machine config. A project's `.karya/karya.json` can turn Code Mode off, never on. Project hooks don't run until you `/hooks trust`, and project MCP servers (`.mcp.json`, `opencode.json`) don't start until you `/mcp trust`.

## Drive it from a script

`karya ctl` drives a running terminal UI from a script or another agent: type, send, approve, deny, read, wait. It is an owner-only unix socket in `~/.karya/run`. No TCP.

Karya's own end-to-end tests drive it this way.

There is also `karya rewind`, `karya export` to Markdown, `karya thread` for persistent session threads, `karya mcp` to serve thread tools over MCP, and `karya acp` so an editor that speaks ACP can use it.

## Know what it costs

The main agent's calls land in a local usage ledger, `~/.karya/usage/YYYY-MM.jsonl`. Token counts only.

Sub-agents, threads and compaction are not in it yet. If you use them, the real number is higher.

`/usage` shows today, week, month or all, for this folder or every folder: input, output, cache read, cache write and an estimated cost. Prices come from shipped defaults merged with your own `~/.karya/prices.json`.

An unknown model says `unknown`. Not `$0`.

And when the context looks too big, `/context` shows what is in it, part by part: system prompt, rules files, tools, each MCP server, messages.

## When a turn goes wrong

A tool call fails halfway. The provider times out. Now the history has a tool call with no result, and the next request gets rejected.

Karya cleans that up before every send. Orphaned tool calls and results are left out.

Made a mess? `/rewind` goes back to an earlier prompt and puts back the files Karya's edit tools changed. No Git needed. Bash changes are not undone, and it tells you that.

Context too big? `/compact` when you ask. The log on disk still keeps every message.

## Where it is weak

I would rather say this myself.

- **It is young.** v0.1.8. Expect rough edges and fast changes. Far fewer people have used it than the tools I mentioned at the start.
- **macOS is where I test.** Linux and Windows builds exist and pass `go vet`, but they get less daily use. The macOS binaries are ad-hoc signed, not notarized.
- **ACP agents keep their own loop.** When Codex or OpenCode runs through Karya, it brings its own tools. The harness choice doesn't apply, and `/compact` and `/rewind` refuse because the agent owns its history.
- **No subscription login.** Bring an API key, run a local model, or drive an agent CLI you are already signed in to.
- **Two permission modes.** Ask, or never ask. Plus a read-only Plan Mode. No accept-edits mode.
- **No editor extension, no Homebrew tap, no plugin marketplace.** Extensions are plain folders.
- **Freehand needs a POSIX shell.** The tn-tool bridge uses named pipes, so on Windows freehand refuses and points you to standard or codemode.

If you want the most polished experience today, or a vendor's own subscription, use that vendor's agent. It is the right tool for that.

Karya is for when you want control of the model, the keys, the harness and the server, and you accept a young tool to get it.

## Try it

```sh
curl -fsSL https://raw.githubusercontent.com/muthuishere/karya/main/install.sh | sh
```

Then open any folder and run `karya connect` once, then `karya`. No API key? Run Ollama or LM Studio and pick a local model.

If you don't use npm, `install.sh` and `install.cmd` in the repo do the same, with the checksum verified.

https://github.com/muthuishere/karya

https://muthuishere.github.io/karya/

The model will keep changing. The part around it should be yours.
