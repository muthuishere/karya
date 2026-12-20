# Code Mode

In Code Mode the model sees two tools, **REPL** and **Poll**, instead of the full tool list. It writes short JavaScript that calls Karya's tools as functions, so one script can read, search, edit and test in a loop that would otherwise take a model round-trip per call.

The engine is [clicodemode](https://github.com/muthuishere/clicodemode) (v0.8.0, pinned in `core/go.mod`). Karya adds the tools, permissions, hooks and the session layer on top. Issue: #28. Model switching on failure: #25.

## Turn it on

It is **off by default**.

| where | how |
|---|---|
| one session | `/codemode on`, `/codemode off`, `/codemode` (status), `/codemode reset` |
| this shell | `KARYA_CODE_MODE=on` (or `off`) |
| your machine | `~/.karya/karya.json` → `"code_mode": {"enabled": true}` |
| a policy | `"code_mode": {"enabled": false}` turns it off; nothing overrides that |

A folder's `.karya/karya.json` or `karya.local.json` can turn it **off** but never **on**, so a cloned repo can't switch a user into it.

The first rule that applies wins:
1. ACP and exec providers (claude, codex, agy, …): always off, since they bring their own tools.
2. Policy off.
3. This session already fell back to normal tools.
4. `/codemode on|off` for this session.
5. `KARYA_CODE_MODE`.
6. The folder's `enabled: false`.
7. Your `enabled` setting.
8. The per-model rule.

Full config:

```json
"code_mode": {
  "enabled": true,
  "fallback_after": 3,
  "models": { "openrouter/x-ai/grok-4.7": "on", "agy/gemini-3.8-flash-low": "off" }
}
```

A model rule is `on`, `off` or `auto` (the default). `auto` starts a model in normal mode once it has fallen back 3 times.

## What a script can call

Every call goes through the same path as a normal tool call. Permission rules, hooks (including ask and deny), key redaction, output caps and the `.karya/` filter all apply.

| namespace | example |
|---|---|
| core tools | `await tools.read({path: "calc.py"})`, `tools.edit`, `tools.write`, `tools.grep`, `tools.glob` |
| shell | ``await $`git log -n 5 ${branch}` `` turns each `${…}` into exactly one quoted argument (POSIX shells only for now) |
| MCP | `await mcp.github.search_issues({q: "bug"})`. Servers that connect late appear without a restart |
| skills | `skills.search("release")`, `skills.load("name")` |
| sub-agents | `agent.run({type, prompt})` |
| web | `web.fetch`, `web.search` (the browser allowlist from #24 still applies) |
| schemas | `describe("mcp.github")` returns tool schemas on demand |
| misc | `sleep(ms)`, `console.log` (captured, not printed) |

The language is the clicodemode subset: no generators, `eval`, `delete`, getters or setters, or dynamic import. Regex (RE2), `switch`, classes, `Map`/`Set`/`Date` and tagged templates all work.

## How a run behaves

- **Checked first.** Syntax, unknown functions and literal arguments are checked against each tool's schema before anything runs. A failed check fires no tools and returns `line`, `col`, `kind`, `message` and a snippet.
- **Variables persist.** Top-level declarations stay for the next REPL call in the session. A later call may redeclare a name.
- **Long work detaches.** After about 30 s the REPL returns a handle and the work keeps running. `Poll` collects its output, results and errors.
- **Permission prompts pause the clock**, so a slow approval doesn't time a script out.
- **A denied call fails only that call.** The script can `try/catch` it.
- **Preview:** `REPL({code, dry_run: true})` lists the tool calls the script would make with their verdicts (allow, ask or deny) and runs nothing. PreToolUse hooks are not consulted in a dry run.
- `/clear` closes the session's scripts. So does the server shutting down.

## Fallback for models that can't drive it

After `fallback_after` (default 3) model-caused failures in a row (syntax, unknown function, bad arguments or an uncaught error), the session switches to normal tools mid-turn and says so in the transcript. Denials, cancels, timeouts and network errors don't count.

Each model's fallbacks are recorded in `~/.karya/cache/codemode-models.json`. `/codemode reset` clears that record. The hook point for switching to another model (#25) is `codeModeFellBack` in `core/server/codemode_fallback.go`.

## Command line

```
karya code check script.js        # exit 0 ok, 1 diagnostics, 2 usage; --json for machine output
karya code check -                # read the script from stdin
karya code ops [--json]           # the functions a script can call (MCP ops only exist inside a running session)
```

## Code map

| file | what |
|---|---|
| `core/codemode/` | config and on/off decision, script checks, `$` quoting |
| `core/server/codemode.go` | per-session script session and the tool surface |
| `core/server/codemode_repl.go` | the REPL and Poll tools |
| `core/server/codemode_ops.go` | the namespaces bridged to Karya's tool executor |
| `core/server/codemode_fallback.go` | the fallback ladder |
| `core/cli/code/` | `karya code check` and `karya code ops` |

## Known gaps

- `karya eval` (normal vs Code Mode, per model) isn't built. It decides when Code Mode becomes a default.
- A server that drops mid-session isn't detected. Its ops are removed only on reconnect or on a failed connect.
- Two terminals on one session: ending it in one closes the other's scripts.
- A backgrounded script reports to the turn that started it.
- `$` quoting is POSIX only.
