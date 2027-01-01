# Exec providers: bring your own adapter

An `exec` provider is a program you write. Karya runs it once per turn, and it answers however you choose: a model API, a local model, another agent's CLI, a script.
Karya ships no adapter programs (its one built-in text CLI entry is `agy`). You own the adapter and you are responsible for the terms of whatever it calls.

> **Your accounts, your terms.** An adapter runs on whatever login or key it uses. Karya never sees it and never bills for it. Check the terms of every service your adapter calls.

There are three ways to plug something in, from least to most work:

| you have | use | effort |
|---|---|---|
| a CLI that prints an answer (`claude -p`, `gemini -p`, `ollama run`, `llm`, a script) | `kind: exec`, `format: text` | one config entry |
| an agent that speaks ACP (Zed's protocol) | `kind: acp` | one config entry |
| anything else, with tool rows and asks | `kind: exec` (NDJSON, below) | a small program |

## Configure

A text CLI that can list its models gets two more optional fields. `modelsCmd` prints one `<id>  <name>` per line; lines ending in `...` or `:` are skipped. `modelArgs` is appended (with `{model}` filled in) when the chosen model isn't `default`. The built-in `agy` entry uses `"modelsCmd": ["agy","models"]` and `"modelArgs": ["--model","{model}"]`.

Exec providers go only in the machine file `~/.karya/karya.json`. A folder config may not declare one, so a cloned repo can never make Karya run a program through a provider. The folder's other ways to name a program are gated as well: project MCP servers (`.mcp.json`, `opencode.json`) do not start until you `/mcp trust` them, and project hooks do not run until you `/hooks trust` them ([Usage](usage.md#mcp-servers-and-trust)).

```json
{
  "provider": {
    "mine": {
      "kind": "exec",
      "command": ["node", "/path/to/karya/provider.js"],
      "env": ["MY_SETTING=1"],
      "models": { "fast": {}, "deep": { "context": 200000 } },
      "defaultModel": "fast"
    }
  }
}
```

Use it with `/model mine` or `/model mine/deep`.

### Any CLI (`format: text`)

```json
{
  "provider": {
    "gem":   { "kind": "exec", "format": "text", "command": ["gemini", "-p", "{prompt}", "-m", "{model}"], "defaultModel": "gemini-2.5-flash" },
    "local": { "kind": "exec", "format": "text", "command": ["ollama", "run", "{model}"], "defaultModel": "qwen2.5:7b" },
    "cc":    { "kind": "exec", "format": "text", "command": ["claude", "-p", "{prompt}"],
               "askArgs": ["--permission-mode", "default"], "bypassArgs": ["--permission-mode", "bypassPermissions"] }
  }
}
```

- `{prompt}`, `{model}` and `{cwd}` are filled into the arguments. With no `{prompt}`, the prompt goes to stdin (as `ollama run` above reads it).
- Everything the CLI prints is the answer, streamed. Exit 0 ends the turn; any other exit fails it with the CLI's stderr.
- `askArgs` / `bypassArgs` go right after the program name for Karya's default and bypass modes. The CLI can't ask through Karya, so give it flags that make it safe on its own in default mode.
- Earlier turns are not sent. A CLI with its own memory (`claude -p --continue`) keeps it; others start fresh.

### Any ACP agent (`kind: acp`)

```json
{
  "provider": {
    "myagent": { "kind": "acp", "command": ["my-agent", "--acp"],
                 "askMode": "ask", "bypassMode": "full-auto", "defaultModel": "default" }
  }
}
```

- `askMode` / `bypassMode` are the agent's own session mode ids, sent once with `session/set_mode`. If the agent takes a flag instead, use `askArgs` / `bypassArgs`.
- The model after the slash (`/model myagent/some-model`) is passed to the agent unchanged; `default` leaves the agent's choice.
- The agent's permission requests come to you as Karya asks (or are allowed in bypass mode).
- Built in: `claude`, `codex`, `grok`, `copilot`, `kimi`, `devin`, `opencode`; and `agy` (Antigravity CLI, Google's Gemini agent) as a text CLI, since it has no ACP mode. Your entry with the same id overrides any field of a preset.

## Found automatically

With no config at all, Karya uses what this machine has:

- **Agents** on PATH: `claude` (via its ACP adapter), `codex`, `grok`, `devin`, `opencode`, `gemini`.
- **API keys** for the built-in providers (OpenRouter, Anthropic, OpenAI, Google, DeepSeek, xAI, Groq, Mistral), from the environment or from your `sec` vault under the same name (`OPENROUTER_API_KEY`, ...). Karya reads the value in its own process; it never reaches a prompt or a log.
- **Local servers**: Ollama (`:11434`) and LM Studio (`:1234`) when they are running.

`/models` lists every model they offer, with claude, openrouter, codex and grok first. The default model is the first of those that is ready.

## models.json: add your own

`~/.karya/models.json` (or `<folder>/.karya/models.json`) adds models to any provider, or new providers, without touching `karya.json`:

```json
{
  "openrouter": { "models": { "acme/brand-new-model": { "context": 200000 } } },
  "mybox":      { "baseURL": "http://10.0.0.5:8000/v1", "key": "env:MYBOX_KEY", "models": { "qwen3-32b": {} } },
  "cc":         { "kind": "exec", "format": "text", "command": ["claude", "-p", "{prompt}"] }
}
```

Every field from `karya.json`'s `provider` section works here. A model's entry takes, besides `context`:

```json
{ "mybox": { "models": { "qwen3-32b": { "context": 32000, "maxOutput": 8000, "compactAt": 0.6, "params": { "temperature": 0.2 } } } } }
```

- `maxOutput`: the request's `max_tokens` (replaces the 4096 default on the anthropic style).
- `compactAt`: where compaction starts for this model: a fraction of the window (0 to 1), or a token count when above 1. Wins over `KARYA_COMPACT_FRACTION`.
- `params`: extra request body keys (`temperature`, `reasoning_effort`, ...), added only when the request does not set them.

A folder's file may set these too: they change a request's size and shape, not where it goes. A folder's file may not declare commands, and may not set a `baseURL` on a provider that has a key, so a cloned repo can't run programs or send your key elsewhere through provider config. Project MCP servers wait for `/mcp trust` ([Usage](usage.md#mcp-servers-and-trust)).

## Test your adapter

`term/e2e` runs the real `karya` binary against one fake of each kind (`cd term && go test ./e2e -v`). To check real agents with your own logins:

```sh
KARYA_E2E_LIVE="opencode/opencode-go/beam-free,myagent/default" go test ./e2e -run Live -v
``` `/providers` shows whether the command was found.

## Protocol (v1)

Messages are newline-delimited JSON on stdin and stdout. Karya ignores any stdout line that is not JSON. stderr goes to the karyad log.

**1. Karya → adapter, first stdin line:**

```json
{"type":"turn","v":1,"session":"20261101-…","model":"deep","mode":"default","cwd":"/abs/folder",
 "prompt":"the new user message","history":[{"role":"user","content":"…"},{"role":"assistant","content":"…"}],
 "state":"whatever you returned last turn"}
```

- `history` holds this session's earlier turns as plain text, so the session can move between providers.
- `state` is opaque. It is the last `state` event you sent for this session and provider, for example your backend's own session id.
- `mode`:
  - `default`: send an `ask` before doing anything that changes files or runs commands.
  - `bypass`: the user has said never to ask.

**2. Adapter → Karya, stdout events, in any order and as many as you like:**

| type | fields | effect |
|---|---|---|
| `text` | `text` | streamed assistant text (append) |
| `tool_call` | `id`, `name`, `args` | shows a tool row (`bash` with `args.command`, `edit` with `args.path`, …) |
| `tool_result` | `id`, `name`, `output`, `is_error` | completes that row |
| `ask` | `id`, `question`, `options?` | the user is asked; the answer arrives on stdin |
| `usage` | `input_tokens`, `output_tokens`, `cache_read?`, `cache_write?`, `context_tokens?` | `/usage` totals; `context_tokens` (the newest model call's full prompt size, cached tokens included) is the status bar's context number and `/context`. Without it the status bar shows no context number: Karya does not guess from `input_tokens`. |
| `state` | `state` | kept for this session's next turn |
| `error` | `error` | the turn fails with this message |
| `done` | — | the turn succeeded; exit after it |

**3. Karya → adapter, answers on stdin:** `{"type":"answer","id":"q1","ok":true,"answer":"yes"}`

`ok:false` means the user declined or cancelled. Treat it as "no". When the `ask` had `options`, `ok` is true only for one of those options or a plain yes; anything else the user typed comes back as `ok:false` with their words in `answer`, which you can pass to your model as the reason.

**Lifecycle**

- Cancel (Esc) kills the process.
- Karya closes stdin after `done` or `error`.
- Exiting without `done` is an error.
- Karya saves the turn, as the prompt plus all `text`, after `done`.
- Exec providers don't use Karya's compaction. Trim `history` yourself if your backend needs it.

## Skeleton

[`examples/provider.js`](examples/provider.js) handles the protocol. Replace `answer()` with your call.
