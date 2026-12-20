# Toolnexus request: prompt cache follow-ups (Go first)

From Karya, against `github.com/muthuishere/toolnexus/golang` v0.28.0. Karya works around some of these on its side today. Those workarounds are in `core/server/cacheadapter.go`, `cacheplan.go`, `cachetel.go` and `promptcache.go` (issue #15), and each item below says which ones can be removed once the engine does the work.

Ordered by cost saved.

## 1. Summaries should reuse the parent's cached prefix (largest cost)

`agents.Compactor`'s `Summarize` callback gets `older []any`. Karya can only send that history as a new request: a different system prompt, no tools, and the history JSON-encoded into one user message (`core/server/compact.go` `summarizeWith`). Compaction runs at about 115k tokens, so that whole context is billed as uncached input on every compaction and every `/handover`.

The parent session already holds a cached prefix (tools, then system, then messages) for that exact history.

Request: `Client.Fork(ctx, tk *Toolkit, messages []any, instruction string) (string, error)`, or a `Compactor` mode that does the same. It should:
- build the body exactly as the next request would: the same tools array (the frozen tier plan), the same system prompt, the same `tool_choice`, and the same `finalizeBody`/PromptCache marks;
- append `instruction` as the final user message;
- send it with no tools executed and `MaxTurns` 1.

Messages that already went through BeforeLLM should be passed in unchanged, so the bytes match what the parent sent.

## 2. The agents runtime ignores most ClientOptions

`agents/runtime.go` (around line 1243) builds the child client with only BaseURL, Style, Model, APIKey, SystemPrompt, MaxTurns, HTTPClient, WaitFor, Hooks and OnMetric. Three options are missing:
- **PromptCache.** Child loops are never cached. Karya now marks child requests on the wire through `agents.Options.Transport` (`childTransport`, cachetel.go, applying the same `CacheAdapter` as the main session). That workaround re-encodes every request body.
- **Headers.** A provider that needs extra headers, such as gateways and OpenRouter attribution, does not reach sub-agents. This is a correctness bug as well.
- **BodyTransform.**

Request: add `LLMOptions.PromptCache`, `LLMOptions.Headers` and `LLMOptions.BodyTransform`, and pass them through. A child should default to the 5-minute TTL, because its loop has no idle gaps and the 1-hour write costs 2x.

## 3. A TTL per breakpoint

`PromptCacheOptions.LongTTL` applies to all three breakpoints. The best choice for an interactive agent depends on the breakpoint:
- tools and system: `1h`, because they are shared across idle gaps and across sessions in the folder;
- the rolling message breakpoint: `1h` for the main loop, `5m` for children and batch runs.

Request: `PromptCacheOptions{PrefixTTL, MessagesTTL string}`. Longer TTLs must come first, and the engine should validate that.

For Fable/Mythos-class models (cache read 0.025x), the cost guide recommends an optional keep-alive: a `max_tokens: 0` re-send just before the 5-minute expiry. Consider `Client.KeepAlive(ctx, id)`.

## 4. Rotate a key without rebuilding the client

Karya rebuilds a session's client every 40 minutes when the key comes from a command (`keys.CommandTTL`). The rebuild throws away the frozen tool-tier plan. The plan is then recomputed from current usage counts and from MCP tools that connected later, so the tools array, and with it the whole cache, can change mid-session.

Request: `ClientOptions.APIKeyFunc func() (string, error)` and `HeadersFunc`, read for each request. Alternatively, a way to export a plan and seed the next client with it (`ToolTierPlan` is read-only today).

## 5. Anthropic style: keep the system prompt with the conversation

`streamOpenAI` keeps the system message in the stored history, so a resumed or rebuilt session sends the same system prompt. `streamAnthropic` recomputes `c.system(tk)` on every run. The Karya server snapshots it per session in memory (`sessionSystem`), but after a restart the `<env>` date and git snapshot differ, so a resumed Anthropic session misses its cache.

Request: save the system prompt with the conversation for Anthropic style too, for example as a store field or a leading system entry that `emit` strips. A resumed conversation would then reuse it.

## 6. OpenRouter and other OpenAI-compatible hosts

- OpenRouter serving `anthropic/*` caches only content marked with `cache_control`. Karya now adds explicit 1h breakpoints on the system message and on the latest user message through `BodyTransform` (the `openai-breakpoints` CacheAdapter). This belongs in `applyPromptCache` so all ports get it.
- That still leaves a turn's tool exchanges uncached between requests. OpenRouter's top-level automatic `cache_control` would cover them, but its docs list only some upstreams (Anthropic, Vertex, Azure, Bedrock, Claude Platform on AWS) and do not say what happens on any other. Please confirm the behaviour first, then use it.
- Usage: OpenRouter reports `prompt_tokens_details.cache_write_tokens`. `addUsage` reads only `cached_tokens`, so `CacheWriteTokens` is always 0 for OpenAI style.
- `prompt_cache_key` goes to every OpenAI-style host (ollama, LM Studio, Groq, DeepSeek, and others). Strict servers may reject unknown fields. Consider sending it only to `api.openai.com` and OpenRouter, or let the host turn it off.
- OpenAI extended retention (`prompt_cache_retention: "24h"` on supported models) could hang off `LongTTL` for `api.openai.com`, once checked against the model list.

## 7. Nice to have

`Usage` could carry `cache_creation.ephemeral_5m_input_tokens` and `ephemeral_1h_input_tokens`, so a host can see which TTL it is paying for.

## 8. Per-request usage on the streaming path (added with Karya #15)

Streaming runs report usage once per run: `StreamEvent{Type: "usage"}` is the sum over every LLM call of the tool loop, and `AfterLLM` gets only `{"streamed": true}`. Nobody can see whether one request hit the cache. Karya now meters each request by teeing the HTTP response in its own `ClientOptions.HTTPClient` transport (`cacheRT` / `usageReader` in `core/server/cachetel.go`). That re-parses every SSE line that carries usage.

Request: pass each call's raw usage object in `AfterLLMEvent` (for example `AfterLLMEvent.Usage map[string]any`, or the parsed `Usage` plus the provider's raw object), on the streaming paths as well as the non-streaming ones. Karya could then drop the response tee.

## 9. Anthropic streaming usage may be counted twice

`streamAnthropic` calls `addUsage` for `message_start.message.usage` and again for `message_delta.usage`. `message_delta` usage counts are cumulative. If an event also repeats `input_tokens`, `cache_read_input_tokens` or `cache_creation_input_tokens`, the summed `Usage` counts them twice. Please check this against a live stream. Karya's meter takes the last value per field, so it is safe either way.

Request: merge per field (last value wins) within one message, and sum only across messages.

## 10. Let a host own the marks (a cache adapter seam)

Karya now leaves `ClientOptions.PromptCache` nil and places every breakpoint and `prompt_cache_key` itself in `BodyTransform`, from a session-owned plan with a TTL per segment. That plan covers the static and session split of the system prompt, the moved context block, and the 4-breakpoint budget. The cost is that `toolsWire` is never used, and children still need the transport workaround from item 2.

Request: `PromptCacheOptions.Apply func(body map[string]any)`, or a plan type (segments with TTL and breakpoint), honoured by `finalizeBody` and passed through `agents.LLMOptions`. Main and child clients would then share one marking hook, with no re-encoding.
