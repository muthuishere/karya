---
name: karya
description: How Karya itself works and is configured — add or fix a provider, API key or model (providers.yaml, karya connect, secrets:, sec:/env:/dotenv:/${cmd} references, headers), pick a provider or model (/provider, /model, /models), local servers (ollama, lmstudio), ACP agents (claude, codex, grok, copilot, kimi, devin, opencode), /clear handover and crossmem memory, karya -p, karya acp, and how to report a Karya bug as a GitHub issue. Load when the user asks how to do anything in Karya, something in Karya misbehaves, or a provider/model/key fails.
---

# Karya: configuring it, and reporting what breaks

You are running inside Karya, a coding agent that works in one project folder. This skill is the authoritative description of how it is configured. Answer from it; do not guess at files or flags that are not listed here. When the user wants a change, make it (edit the file or run the command), then tell them to run `/reload` (config) or start a new session.

## Files Karya reads

| file | holds | notes |
|---|---|---|
| `~/.config/karya/providers.yaml` | default model, `secrets:` aliases, providers and their models, headers | the main user file; `$XDG_CONFIG_HOME` honoured; references only, never key values |
| `~/.karya/karya.json` | same shape in JSON (older) | read before providers.yaml |
| `~/.karya/models.json`, `<folder>/.karya/models.json` | just providers → models | |
| `<folder>/.karya/karya.json` | per-folder overrides | may not hold `secrets:`, headers or `${command}` keys (repos get committed) |
| `~/.config/karya/.env`, `~/.karya/.env` | `NAME=value` for `dotenv:NAME` refs | the only place a key value may live, besides the `sec` vault or the environment |
| `<folder>/.karya/HANDOVER.md` | the note the last session left (`/clear`, `/handover`) | read into every new session's prompt |
| `<folder>/.crossmem/` | what other agents (claude, codex, copilot, devin, opencode) did here | written by `crossmem update` after `/clear`; needs the `crossmem` CLI |
| `~/.karya/skills.json`, `<folder>/.karya/skills.json` | `{ "pinned": ["name"] }` skills always listed in the prompt | |

Skills: in the folder, and again in your home directory, Karya uses the first of `.agents/skills`, `.claude/skills` and `.opencode/skills` that has skills (in your home directory the last one is `~/.config/opencode/skills`). MCP servers come from the usual `.mcp.json` style configs. A folder's own servers (its `.mcp.json`, `opencode.json` or project extensions) do not start until the user runs `/mcp trust`, and changing one asks again; `/mcp` shows which are held back. Headless runs (`karya -p`, `karya ask`, `karya acp`) skip them with one stderr line unless given `--trust-project-mcp` or `KARYA_TRUST_PROJECT_MCP=1`.

## providers.yaml

```yaml
model: anthropic/claude-sonnet-5-5        # default "provider/model" for TUI, karya -p, karya acp
smallModel: anthropic/claude-haiku-5-5    # cheap jobs (optional)

secrets:                                  # alias NAME -> where its value comes from
  ANTHROPIC_API_KEY: sec:CLAUDE_KEY       # sec vault, read in-process
  OPENAI_API_KEY: ${op read op://dev/openai/credential}   # any shell command; stdout is the value
  GROQ_API_KEY: dotenv:GROQ_API_KEY       # from ~/.config/karya/.env

providers:
  anthropic: {}                           # built-in preset: only a key is needed (see secrets above)
  mybox:                                  # a custom OpenAI-compatible server
    baseURL: https://llm.example.com/v1
    style: openai                         # or anthropic
    key: env:MYBOX_KEY                    # env:NAME | sec:NAME | dotenv:NAME | dotenv:~/x/.env#NAME | ${command}
    headers:
      X-Org: acme
      Authorization: "Bearer ${MYBOX_TOKEN}"   # ${NAME} expands from env / secrets; ${cmd with spaces} runs it
    models:
      qwen3-32b: { context: 131072 }
  local:
    baseURL: http://127.0.0.1:8000/v1
    noKey: true
```

Rules:
- A **literal key value** anywhere in config is refused. Use a reference. `karya connect` stores values in the `sec` vault and writes the `sec:NAME` reference for you.
- Anything that reads `$NAME` / `${NAME}` / `env:NAME` gets the aliased value from `secrets:`, so other tools' names (ANTHROPIC_API_KEY) keep working without exporting anything.
- A provider whose `headers` carry an auth header (Authorization, x-api-key, api-key, x-goog-api-key, ocp-apim-subscription-key) needs no `key:`.
- Built-in presets: `anthropic`, `openai`, `google` (Gemini API key), `openrouter`, `moonshot` (Kimi, global platform), `deepseek`, `groq`, `xai`, `mistral` (keys `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `OPENROUTER_API_KEY`, `MOONSHOT_API_KEY`, `DEEPSEEK_API_KEY`, `GROQ_API_KEY`, `XAI_API_KEY`, `MISTRAL_API_KEY`), local `ollama` (port 11434 on this machine) and `lmstudio` (port 1234) with no key.
- Cloud: `vertex` (Gemini on Google Vertex AI; the project comes from `$GOOGLE_CLOUD_PROJECT`, e.g. `secrets: GOOGLE_CLOUD_PROJECT: ${gcloud config get-value project}`, and the key is `${gcloud auth print-access-token}`, so run `gcloud auth login` first; model ids look like `google/gemini-…`) and `bedrock` (Amazon Bedrock's OpenAI-compatible endpoint in us-east-1 with an Amazon Bedrock API key in `AWS_BEARER_TOKEN_BEDROCK`; set `baseURL` for another region; it lists gpt-oss models; **Claude on Bedrock is not supported**, it needs SigV4/Converse).
- Agents: ACP agents `claude`, `codex`, `grok`, `copilot` (`copilot --acp`), `kimi` (`kimi acp`; modes default and yolo), `devin`, `opencode` (the agent is the model; needs its CLI installed and signed in: `codex login`, `copilot login`, ...). `agy` (Antigravity CLI) has no ACP: it runs as a text CLI (`agy -p`), so there are no tool rows or permission asks through Karya; default mode adds `--sandbox`, bypass mode `--dangerously-skip-permissions`.
- Keys from a `${command}` are re-run after 40 minutes (`KARYA_KEY_TTL=10m` changes it) and a session's client is rebuilt then, so short-lived tokens like gcloud's keep working.
- Model ids are `provider/model`. The models list comes live from each provider's `/models` endpoint; a model the endpoint does not list can be added under `models:`.
- Changing a file: `/reload` re-reads provider config; the TUI's `/model` then shows the new entries.

## Adding a provider or key: the commands

```
karya connect                       # list providers: ✓ ready / ✗ what is missing
karya connect anthropic             # prompt for the key, store it in the sec vault, write the reference
karya connect groq --env GROQ_API_KEY            # use an env var instead of storing
karya connect openai --dotenv OPENAI_API_KEY     # use ~/.config/karya/.env
karya connect mybox --url https://llm.example.com/v1 --style openai \
    --header "Authorization=Bearer ${MYBOX_TOKEN}" --model qwen3-32b:131072
karya connect local --url http://127.0.0.1:8000/v1 --no-key
```
Every `connect` ends with a live `/models` check against the provider and prints what it found. In the TUI, `/connect <id>` runs the same thing. `/provider [id]` switches provider (to its default model; a provider not set up yet goes to key setup). `/model [name]` switches model within the current provider (no name: pick from its list; `provider/model` also works). `/models [search]` searches every provider's models and switches to the one picked.

## Memory between sessions

- `/clear` first writes `<folder>/.karya/HANDOVER.md` (Goal / Done / State / Next / Gotchas, exact paths and commands) from this session's history, runs `crossmem update` when that CLI is installed, then starts a new session. `/clear skip` clears without the note. `/handover [note]` writes the note without clearing.
- Every new session in the folder gets the handover note and the recent crossmem bundle in its system prompt. If the user asks "where were we", that is the source; verify claims about state before trusting them.
- `KARYA_CROSSMEM=off` turns the crossmem part off.

## Other entry points

```
karya                          TUI for this folder
karya -p "prompt"              one prompt, print the answer (--output-format text|json|stream-json, -c, --resume ID, --bypass)
karya acp                      Agent Client Protocol on stdio, for editors (session/set_model supported)
karya serve --dir <folder>     the per-folder server, normally started for you
```
The server keeps its loaded config; after editing files use `/reload`, or restart it (`pkill -f "karya serve --dir <folder>$"`).

Env switches: `KARYA_WEB=off` (no browser tools), `KARYA_SUBAGENTS=off`, `KARYA_HUDDLE=off`, `KARYA_CROSSMEM=off`, `KARYA_FALLBACK_MODELS=a,b` (same-provider fallbacks on 503/529), `KARYA_TOOL_BUDGET` (tokens for tool schemas).

## When Karya itself misbehaves: file an issue

If you hit a Karya bug (a slash command that errors, a provider that is configured but not ready, a wrong model list, a crash, a tool result Karya mangled) or the user asks for something Karya cannot do, offer to report it. If they agree:

1. Collect: Karya version (`karya --version`, or the banner's `Karya dev <commit>`), OS, the exact command or action, what happened (error text verbatim), what was expected. Redact anything that looks like a key or token; never include file contents from `.env`, vaults or `providers.yaml` values.
2. File it with the GitHub CLI to the Karya repo:
   ```
   gh issue create -R muthuishere/karya --title "<area>: <one line>" --body-file <report.md> --label bug
   ```
   Use `--label enhancement` for a feature request. Write the report to `<folder>/.karya/issue-<yyyymmdd>-<slug>.md` first so the user can read it.
3. If `gh` is missing or the repo refuses (no access or not signed in), keep the report file and tell the user the path so they can open an issue at https://github.com/muthuishere/karya/issues; do not retry other repos.

Never file an issue without the user's go-ahead in this conversation, and never more than one per problem.
