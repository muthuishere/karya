# Toolnexus request: per-call usage, and Anthropic usage counted once (Go first)

From Karya, against `github.com/muthuishere/toolnexus/golang` v0.28.0. Karya works around both items in `core/server/callusage.go`: it reads each model response's usage on the wire, through `ClientOptions.HTTPClient`. Once toolnexus does the work below, that workaround can be removed.

## 1. Report usage per model call, not only per run

`StreamEvent{Type:"usage"}` fires once, at the end of the run (`client.go` 2212, 2550). It carries `Usage`, which is summed over every LLM round trip of the run (`client.go` 466). A turn with five tool round trips therefore reports five prompts added together. That number is right for billing, but no host can use it to answer "how full is the context?", because that needs the newest call's prompt alone.

Nothing else gives the per-call number:
- On a streamed call, `AfterLLMEvent.Response` is `{"streamed": true}`, with no usage.
- `MetricEvent{Event:"llm"}` has per-call `PromptTokens`/`CompletionTokens` but no cache fields. Under Anthropic `PromptTokens` excludes cache reads and writes, so the context cannot be rebuilt from it.

Request (either one):
- emit `StreamEvent{Type:"usage", Usage: &perCall, Total: &runSoFar}` after **every** LLM call, with the existing end-of-run event left as it is; or
- put the call's raw `usage` object (or a `Usage`) on `AfterLLMEvent` for streamed calls too.

Also add `Usage.ContextTokens`, computed by style: openai is `prompt_tokens`, which already includes cached tokens; anthropic is `input_tokens + cache_read_input_tokens + cache_creation_input_tokens`. Every host gets this sum wrong in one direction or the other.

## 2. Anthropic usage is double-counted when message_delta repeats it

`addUsage` (`client.go` 575) **adds** every usage object it sees. In the Anthropic stream it is called for `message_start.message.usage` and again for `message_delta.usage`. Anthropic's `message_delta.usage` holds cumulative counts for the message. When it repeats `input_tokens` / `cache_read_input_tokens` / `cache_creation_input_tokens` (and not only `output_tokens`), they are counted twice.

Karya's test `TestUsageContextAnthropic/repeat=true` (`core/server/callusage_test.go`) shows this. A single call with input 50, cache read 900 and cache write 100, repeated in `message_delta`, comes out of toolnexus as input 100, read 1800 and write 200.

The same risk exists on the openai path: some OpenAI-compatible servers send a cumulative `usage` on every chunk, and those are summed too.

Request: within one call, merge usage fields last-value-wins, and add per call to the run total only once, when the call ends. Karya's `usageBody.parse` does this merge.

## Go test to add

Build a fake SSE server. Call 1 is a tool call reporting `prompt_tokens` 1000 (800 cached). Call 2 is text reporting 1200 (1000 cached). The test expects:
- two per-call usage events, with ContextTokens 1000 then 1200;
- an end-of-run total of 2200.

Write the Anthropic twin with `message_delta` repeating the cumulative fields, and expect one call's numbers counted once.
