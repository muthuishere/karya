# 003 — Provider Gateway And Anthropic Adapter

## Scope

Build the model/provider layer with two explicit boundaries:

1. semantic provider interface used by the agent loop
2. wire gateway configured by URL, API key, and auth header

Phase 1 sends Anthropic Messages-shaped payloads internally.

## Reference Call Path

In the reference runtime the real LLM calls happen in its API client module:

- API-key verification: `anthropic.beta.messages.create(...)`
- non-streaming fallback: `anthropic.beta.messages.create(...)`
- streaming: `anthropic.beta.messages.create({ ..., stream: true }).withResponse()`

Client construction and extra auth/provider complexity lives in `src/services/api/client.ts`.

## Packages

- `lib/model`
- `lib/providers/gateway`
- `lib/providers/anthropic`

## Extractable Contracts

`lib/providers/gateway` should be reusable for any HTTP API that needs:

- base URL
- API key
- auth header name
- auth scheme
- timeout

It must not know about Anthropic, OpenAI, Karya sessions, tools, or prompts.

`lib/model` must not expose provider SDK types.

## Provider Config

Required for real calls:

- `KARYA_LLM_BASE_URL`
- `KARYA_LLM_API_KEY`

Optional:

- `KARYA_LLM_AUTH_HEADER`
- `KARYA_LLM_AUTH_SCHEME`
- `KARYA_LLM_TIMEOUT_MS`
- `KARYA_MODEL`
- `KARYA_EFFORT`

Defaults:

```text
KARYA_LLM_BASE_URL=https://api.anthropic.com
KARYA_LLM_AUTH_HEADER=x-api-key
KARYA_LLM_AUTH_SCHEME=
```

Header behavior:

- `x-api-key` + empty scheme -> `x-api-key: <key>`
- `Authorization` + `Bearer` -> `Authorization: Bearer <key>`

## Intentionally Out Of Scope For V1

- OAuth login
- keychain lookup
- `apiKeyHelper`
- Bedrock
- Vertex
- Foundry
- custom arbitrary headers
- Anthropic Files API
- remote session ingress
- provider-specific region env vars

## Acceptance Criteria

- Agent loop uses `lib/model.Provider`, not Anthropic-specific types.
- Anthropic adapter can build request JSON for tools, messages, system prompt, and streaming.
- Gateway adapter injects configured auth header correctly.
- Tests do not require `KARYA_LLM_API_KEY`.
- OpenAI-style auth through `Authorization: Bearer` works at the gateway layer without changing semantic payloads.

## Tests

- endpoint config defaults
- auth header rendering
- Anthropic request JSON mapping
- Anthropic streaming event parser fixtures
- provider error classification
- fake provider compatibility with `lib/agentloop`
