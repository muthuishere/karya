# 015 — Multi Provider Wire Types And Parser Conversion

## Scope

Add a provider-shape abstraction so Karya can talk to multiple LLM API families without forcing the whole runtime to speak one vendor's wire format.

The immediate motivation is provider compatibility such as:

- Anthropic Messages style
- OpenAI / DeepSeek Chat Completions style
- future Responses-style or gateway-specific variants

This spike is about **request/response shape conversion, stream parsing, model listing, and configuration surfaces**. It is not about OAuth, keychains, remote/cloud sessions, or marketplace/plugin distribution.

## Problem Statement

Current Karya runtime is structurally provider-neutral at the agent loop level, but the actual transport semantics are still Anthropic-first:

- provider calls default to `POST /v1/messages`
- request bodies are Anthropic Messages-shaped
- stream parsing is Anthropic SSE-shaped
- tool-use blocks assume Anthropic content conventions

That means providers such as DeepSeek can authenticate successfully and expose `/models`, but still fail for live generation because the runtime sends the wrong wire format.

## Current Go State

- `lib/model/model.go` defines internal messages, content blocks, tool uses, stream events, and provider interfaces.
- `lib/providers/anthropic/provider.go` translates internal requests into Anthropic Messages payloads and parses Anthropic streaming frames.
- `lib/providers/gateway/client.go` is transport-generic enough for multiple providers, but currently optimized for JSON POST plus SSE streaming.
- `lib/config/config.go` supports base URL, auth header, auth scheme, timeout, model, and effort, but not an explicit provider wire/output type or generic header map.
- `lib/cli/app.go` creates only the Anthropic provider today.

## Reference Path

- `../references/cli-agent/src/services/api/client.ts`
- the reference runtime's API client module
- `../references/cli-agent/src/services/api/`

This repo should not copy the TS layout literally, but it should preserve the architectural idea:

1. internal agent/runtime model
2. provider-specific wire adapters
3. one normalized response/tool/stream model for the rest of the application

## Design Goal

Keep the rest of Karya speaking one internal model while letting each provider adapter:

1. build the right outbound payload
2. parse the right inbound streaming and final response shape
3. normalize models, tool calls, tool results, and text deltas into common Go types

## Proposed Configuration Surface

### Preferred UX

Keep the primary user-facing config intentionally small:

- `provider.base_url`
- `provider.api_key`
- optional `model`
- optional `effort`

Example:

```json
{
  "provider": {
    "base_url": "https://api.deepseek.com",
    "api_key": "$DEEPSEEK_API_KEY"
  },
  "model": "deepseek-v4-flash"
}
```

For the current supported provider set:

- DeepSeek
- Qwen
- Mistral

assume one OpenAI-compatible family by default and derive the rest from `base_url`:

- completion endpoint path
- models endpoint path
- auth header and scheme
- output/wire type

So the normal user path is just:

1. base URL
2. token
3. optional model override

### Low-Level Internal Fields

The runtime will still need internal concepts for:

- output type / wire type
- completion endpoint path
- models path
- additional headers when a supported provider truly needs them

But those should usually be derived from the base URL convention, not required in the main UX for common cases.

Recommended env additions for the internal/provider layer remain:

- `KARYA_LLM_OUTPUT_TYPE`
- `KARYA_LLM_ENDPOINT_PATH`
- `KARYA_LLM_MODELS_PATH`

Config string values should support runtime environment expansion for both `$VAR` and `${VAR}` forms so global `config.json` can safely refer to secrets and deployment-specific endpoints without hardcoding them.

## Packages And Files

Existing files to change:

- `lib/config/config.go`
- `lib/model/model.go`
- `lib/providers/gateway/client.go`
- `lib/cli/app.go`
- `lib/cli/config_command.go`

New files likely needed:

- `lib/model/provider_shape.go`
- `lib/providers/openai/provider.go`
- `lib/providers/openai/stream.go`
- `lib/providers/openai/models.go`
- `lib/providers/factory.go`
- `lib/providers/models.go`

## Internal Contracts

### 1. Provider Shape

Introduce an explicit provider/output type enum or string contract in config/model layer.

Example values:

- `anthropic-messages`
- `openai-chat-completions`

### 2. Outbound Builder

Each provider adapter owns a builder:

- internal `model.Request` -> provider wire request

This includes:

- system prompt mapping
- messages mapping
- tools / function definitions mapping
- tool result mapping
- stream enablement

### 3. Inbound Normalizer

Each adapter owns a parser/normalizer:

- provider final response -> internal `model.Response`
- provider stream frames -> internal `model.StreamEvent`

The rest of the runtime should not need to know whether a delta came from:

- Anthropic `content_block_delta`
- OpenAI `choices[].delta.content`
- OpenAI tool call chunking

### 4. Model Listing

Add a small provider-facing model listing surface:

- generic `ListModels(ctx)` contract
- normalize provider-specific model metadata into a stable internal shape

Suggested internal type:

```go
type ModelInfo struct {
    ID          string
    Provider    string
    DisplayName string
    Raw         map[string]any
}
```

This is enough for:

- `karya model list`
- debugging provider integration
- validating configured model IDs

## Acceptance Criteria

- Karya can be configured with just `base_url` and `api_key` for the currently supported providers.
- DeepSeek, Qwen, and Mistral are treated as the first-pass supported provider family and resolve their internal endpoint/auth/output settings automatically.
- An OpenAI-compatible adapter can call `/chat/completions` and normalize the final response into the same internal message/content model used elsewhere.
- Streaming adapters normalize provider-specific delta frames into shared `assistant_delta` events.
- Tool calls and tool results have one shared internal representation regardless of provider wire format.
- A model-listing path exists and can list DeepSeek/Qwen/Mistral-style models from `/models`.
- `config show` surfaces both the simple configured base URL and the effective resolved output type, endpoint path, models path, and extra headers without leaking secrets.
- config-loaded string values support `$VAR` and `${VAR}` expansion at runtime before provider selection.
- the provider factory in `lib/cli/app.go` can choose the correct adapter from config alone.

## Tests

- config parsing for `output_type`, `endpoint_path`, `models_path`, and `headers`
- Anthropic adapter regression coverage
- OpenAI/DeepSeek final response normalization
- OpenAI/DeepSeek streaming delta parsing
- tool-call normalization across providers
- model list normalization from `/models`
- provider factory selection tests

## Sequencing Notes

- Land before making DeepSeek the default global provider for Karya.
- Reuse the existing internal `model.Message`, `model.ContentBlock`, `model.ToolUse`, and `model.StreamEvent` shapes where possible.
- Keep gateway transport generic; do not bake DeepSeek-specific behavior into `lib/providers/gateway`.
- This spec is a local-runtime/provider compatibility spike and does not depend on remote/cloud session work.

## Non-Goals

- OAuth or account selection
- remote/cloud session transport
- vendor-specific management APIs beyond model listing
- custom provider adapters in this phase
- forcing every provider to support every tool or stream behavior on day one
