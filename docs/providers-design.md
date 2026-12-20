# Karya: managing providers and models, plus ACP (design)

Date 2026-11-01. Design only. Nothing in this file has been implemented.

## 0. How Karya works today (checked in the code)
- `core/cmd/karyad/main.go:168` `configure()` builds `server.Provider{BaseURL, Model, Style}` from `KARYA_BASE_URL`, `KARYA_MODEL`, `KARYA_STYLE` and `KARYA_CONTEXT_WINDOW`. A backend JSON (`loader/backend.go`: baseURL/style/model) can override those values. If no style is set, it uses `openai`.
- The provider is set once for the whole process (`server/engine.go:37`, `engine.go:233` passes `e.provider.Model` into every client). There is no way to choose a model per session.
- Toolnexus `client.go:27-31`: `ClientStyle` has only two values, `openai` and `anthropic`. Toolnexus has no API for listing models.
- **There is a bug that must be fixed before anything else.** `resolveKey()` (`client.go:644`) always tries `OPENROUTER_API_KEY` first, then falls back to Anthropic or OpenAI keys. If several keys are set, Karya can send the OpenRouter key to api.openai.com, or the OpenAI key to Anthropic. The fix: each provider entry names exactly one key, and Karya passes it through `Options.APIKey`. The fallback chain stays only for when no config exists.

## 1. How opencode does it
Source: https://opencode.ai/docs/providers/
- `opencode.json` has a `provider.<id>` map. Each entry has `npm` (which AI-SDK adapter to use: `@ai-sdk/openai-compatible` for chat/completions, `@ai-sdk/openai` for responses), `options.baseURL`, `options.apiKey` (accepts `{env:VAR}`), `options.headers`, and `models.<id>.{name, limit.context, limit.output}`. It also supports a `whitelist` and a `blacklist`.
- The `/connect` TUI command asks for a key, or runs a login flow, and writes it to `~/.local/share/opencode/auth.json` as plaintext JSON. `opencode auth list` shows what is configured. Bedrock relies on env vars.
- Its catalog is **models.dev**: it covers 75+ providers, and context/output limits are filled in automatically for providers it knows.
- Models are named `provider/model`. The top-level `model` key is the default, and `small_model` handles cheap jobs such as titles. `/models` is the picker.
- "Other" provider: run `/connect`, choose Other, pick an id, give a key, then define it in the config.

**What Karya should copy:** `provider/model` names, the `{env:VAR}` indirection, models.dev for metadata, and `small_model`.
**What Karya should do better:** never store keys in a plaintext file. Use the keychain or `sec`.

## 2. Built-in providers
"Built in" here means just a preset (base URL, style, key env var, models endpoint). Anything else is a config entry.

| Built-in | Why | Style | Key env | Models list |
|---|---|---|---|---|
| anthropic | Top coding-agent share; our primary | native `anthropic` (prompt caching via cache_control) | ANTHROPIC_API_KEY | GET /v1/models |
| openai | Largest share | `openai` chat/completions now; `responses` style later for reasoning models | OPENAI_API_KEY | GET /v1/models |
| google (gemini) | #3 share, huge context | OpenAI-compat endpoint `generativelanguage.googleapis.com/v1beta/openai/` now; native later only if caching or tool fidelity needs it | GEMINI_API_KEY | GET /v1beta/models (native) |
| openrouter | Long-tail gateway (DeepSeek, Qwen, Mistral, Grok…) with one key; already the default in Toolnexus | `openai` | OPENROUTER_API_KEY | GET /api/v1/models (includes context + pricing + `supported_parameters` incl. tools) |
| ollama | Local default | `openai` at `localhost:11434/v1` | none | GET /api/tags or /v1/models |
| lmstudio | Local, second choice | `openai` at `localhost:1234/v1` | none | GET /v1/models |

**Config entries, not built in:** Groq, xAI, DeepSeek, Mistral, Together, Fireworks and Cerebras all expose OpenAI-compatible endpoints, so each takes one 4-line config entry. Ship them as commented examples in the docs. OpenRouter already reaches these models.

**Later, behind demand:** Azure OpenAI (needs a deployment-name URL plus an `api-version` query parameter), Bedrock (SigV4 signing, Converse API) and Vertex (OAuth via ADC). Each needs its own auth code, so none fits as a config entry. Only build them when an enterprise user asks.

**Market-share caveat:** I did not fetch 2026 share data in this pass. The table follows widely reported usage (OpenRouter rankings, where Anthropic, OpenAI and Google lead coding tokens) and should be checked against https://openrouter.ai/rankings before shipping.

## 3. Model catalog strategy: three layers
1. **Live `/models` call to each provider** decides *what exists* and whether the key works. Its result is cached for 24 h in `~/.karya/cache/models/<provider>.json`. `/models refresh` forces a new fetch.
2. **models.dev JSON** (`https://models.dev/api.json`) supplies *metadata*: context and output limits, tool_call, reasoning, attachment, cost in/out/cache. Fetch it weekly into the cache, and bundle a snapshot (embedded with `go:embed` at build time) for offline first runs.
3. **Overrides** in a config `models.<id>.limit` entry take precedence over both.

**Join rule:** take the id from the live list and look it up in models.dev under `provider/id`. If there is no metadata, fall back to `contextWindow: 128000` and `tools: unknown`, and show a warning. Karya needs `limit.context` for `compactAt()` (`engine.go:326`), and `tool_call` to filter the `/model` picker. Price is shown to the user only; it is not a selling point.

## 4. ACP (Agent Client Protocol)
Sources: https://agentclientprotocol.com/protocol/overview and https://agentclientprotocol.com/protocol/tool-calls
- **Transport:** JSON-RPC 2.0. The editor spawns the agent as a subprocess and talks over stdio, one JSON message per line.
- **Methods Karya must implement as the agent:** `initialize` (capabilities), `authenticate` (a no-op, because keys are resolved locally), `session/new` (cwd plus MCP servers from the editor), `session/prompt` (returns a stopReason), and the `session/cancel` notification. Optional methods: `session/load` (maps onto our ConversationStore) and `session/set_mode`. Model selection: the spec has session config options (`configOptions` with a model category / `session/set_config_option`, along with an older unstable `session/set_model`). **I could not confirm this from the overview page; check the schema** before building on it.
- **How our frames map to ACP:**
  - Assistant text deltas → `session/update` `agent_message_chunk`
  - Reasoning → `agent_thought_chunk`
  - Tool start → `tool_call` {toolCallId, title, kind (read/edit/execute/search/fetch/other), status pending, rawInput, locations}
  - Tool result → `tool_call_update` {status completed/failed, content (text, or a diff {path, oldText, newText} for edits)}
  - Compaction → the context-compaction update
  - Slash commands → `available_commands_update`
- **Permissions:** our ask/answer becomes `session/request_permission` with the options `allow_once`, `allow_always`, `reject_once` and `reject_always`. Karya owns the "always" memory. Our two modes map cleanly: in default mode Karya asks, and in bypass mode it never sends a request.
- **fs/terminal client capabilities:** in v1, keep Karya's own builtins. Later, optionally route writes through `fs/write_text_file` so the editor shows unsaved buffers and diffs.
- **Shape:** `karya acp` is a stdio adapter process that turns ACP into the existing karyad wire format. It reuses the per-folder server and does not create a second engine. Effort: about 3–5 days for the core methods plus permission and tool mapping, and about 2 more days for load, modes and model config.
- **Karya driving other ACP agents** (Claude Code, Gemini CLI, Codex adapters) as sub-agents: about 1 week. Defer it until the agent side ships.

## 5. Proposed Karya design
**Config files:** `~/.karya/config.json` holds global settings. `<folder>/.karya/config.json` is per folder and wins key by key. Environment variables `KARYA_*` still win last, for backward compatibility.
```json
{
  "model": "anthropic/claude-sonnet-5-5",
  "small_model": "anthropic/claude-haiku-5-5",
  "provider": {
    "anthropic": { "key": "keychain:karya/anthropic" },
    "groq": { "style": "openai", "baseURL": "https://api.groq.com/openai/v1",
              "key": "env:GROQ_API_KEY",
              "models": { "llama-4-70b": { "limit": { "context": 131072 } } },
              "whitelist": [] }
  }
}
```
Provider ids that match a built-in preset inherit `style`, `baseURL` and `models`; only `key` is needed. Folder configs **may not hold `key` values other than `env:` references**, because repos get committed.

**Key sources:** `key` takes one of:
- `env:NAME`
- `keychain:service/account`, using macOS Keychain or libsecret through `zalando/go-keyring`
- `sec:NAME`, which resolves through `sec run NAME -- …` or a `sec get` broker

The resolved value is passed straight into `Options.APIKey`. It is never logged, never written to the wire, and never echoed by `/connect`.

**CLI and slash commands:**
- `karya connect [provider]` and `/connect` prompt for the key with no echo, store it in the keychain (or record a sec name), test it with GET /models, and print the model count.
- `karya models [provider]` and `/models` list models joined with metadata (context, tools ✓, $/M).
- `/model <provider/model>` switches the current session, starting from the next turn. `/model` with no argument opens the picker.
- `karya model --default x` writes the folder config. `--global` writes `~/.karya`.

**Wire changes:**
- `Provider` moves from process scope to a resolver: `Resolve("anthropic/x") → {BaseURL, Style, Key, ContextWindow}`.
- `session.model` is set by `session/new` or by a new `set_model` frame, and is persisted with the conversation.
- An optional `model` field on each turn overrides it for that turn.
- New frames: `models.list` and `providers.list` (connected or not, never the key).
- The Toolnexus client is already built per turn (engine.go), so switching models costs nothing. Switching styles (anthropic ↔ openai) mid-conversation requires the store to hold messages in a neutral format; verify this in Toolnexus.

## 6. Risks
1. **Key routing:** the `resolveKey` fallback can leak the wrong key to the wrong host. Fix it first (see §0).
2. **Switching style mid-session:** Anthropic and OpenAI tool-call and thinking blocks do not convert losslessly. The Anthropic "thinking blocks cannot be modified" error is likely on the switch back. Either compact or summarize on a cross-style switch, or warn the user.
3. **Prompt cache:** every model switch starts a cold cache. Show this in `/model`. The cache-hit goal still holds for each model.
4. **Catalog drift:** models.dev ids differ from live ids (dated suffixes, OpenRouter vendor prefixes). Join with a normalizer, and use the conservative default when no match is found.
5. **OpenAI-compatible APIs are not identical:** Gemini, Groq and Ollama each handle `tool_choice`, parallel tools, streaming usage and `max_tokens` vs `max_completion_tokens` differently. Each preset needs small capability flags.
6. **ACP churn:** the spec is still pre-1.0 in places (model/config options). Pin a schema version and isolate it in the adapter.
7. **Keychain gaps:** headless Linux and SSH sessions have no keychain, so fall back to `env:` or `sec:` and never to a plaintext file.
8. **Secrets in folder config:** reject literal keys there, and lint for them with `sec seal --check`.

## 7. What to reuse from wfnexus
Paths are in `wfnexus-main/apps/api`. Source: the wfnexus session's reply. I have not opened these files myself.
- **Provider registry:** the `catalog.Provider` struct (`internal/catalog/catalog.go:46`, kinds http|cli|acp `:25`) and `registries.json` (about 30 providers). Use it as Karya's preset table instead of writing a new one. The built-in list in §2 then just picks which of those to show by default.
- **Live model listing:** `engine/adapters.go:65` (ProviderModels) for each provider. Prices: `internal/catalog/prices.go:93` plus prices.json. wfnexus has **no context-window metadata**, so the models.dev layer in §3 is still new work, and wfnexus could use it too.
- **Key resolution:** env-var names only, looking in the step env first and then the process env, and the error names the variable (`engine/provider.go:142-155`). This matches the `env:` path and fixes the Toolnexus routing bug (§0). wfnexus has no keychain support, so Karya's `keychain:`/`sec:` resolvers would be new work that wfnexus could also use.
- **ACP model discovery:** `devinadapter/acp.go:488-560` parses the `configOptions` model select and also the legacy shape. This confirms the open question in §4. Re-read the setting after `set` to make sure the switch took (`acp.go:538`). There is also a spike at `toolnexus-acp110/spikes/acp-models`.
- **Driving other agents:** `devinadapter/` already treats claude, codex, opencode and devin as a "model" over CLI or ACP, with the agent's own tools off and the host's tools on. This is the "Karya drives other ACP agents" item, and it is mostly built. Lowered from about 1 week to porting or extracting.
- **Model fallback per run:** `engine/provider.go:355` (providerChain) and step `model:`/`provider:`. This can serve as a reference for the per-turn override.

**Recommendation:** move catalog, registries, prices, key resolution and the ACP adapter out of wfnexus into Toolnexus Go, so that wfnexus and Karya share one package. Karya adds models.dev and the keychain/sec resolvers to that package. This needs owner sign-off because it changes wfnexus. It also fits the "Toolnexus Go-first" direction.
