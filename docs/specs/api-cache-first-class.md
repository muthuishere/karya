# Spec: First-Class API Cache Architecture

Status: partly implemented in Karya (#15): no byte replay of tool descriptors (churn is detected and logged instead), summary calls not cached; engine follow-ups in docs/toolnexus-requests/prompt-cache.md (items 2, 3, 8-10) · Owner: core/server + toolnexus interface · Replaces the `promptcache.go` patch layer

## Problem
Prompt caching today is assembled per-request at the edge: toolnexus marks an Anthropic prefix
and sends `prompt_cache_key` for OpenAI-style providers; `promptcache.go` patches OpenRouter-
serving-Anthropic via a BodyTransform, and the subagent runtime builds clients with no cache
options at all. Consequences: every subagent request re-sends tools+system uncached, provider
coverage is a special-case ladder, and there is no visibility into whether caching is actually
working (no cache-hit telemetry), so a silent cache miss burns full price forever.

## Goal
Make the cache a **first-class, session-owned structure**: the session owns a stable,
cache-optimized request prefix; every provider wire format maps that prefix onto its own
caching mechanism; every call reports cache effectiveness.

## Design

### 1. Canonical cache plan (session-owned)
Each session owns a `CachePlan`, computed once per structural change (not per request):
```go
type CachePlan struct {
  Segments []CacheSegment // ordered, stable
}
type CacheSegment struct {
  ID      string // "system_static", "tools", "env_context", "rules", "transcript_tail"
  Scope   string // "global" | "org" | "session"
  TTL     string // "" (provider default/5m) | "1h"
  Breakpoint bool
}
```
- Segment **order is stable across turns**: system (static sections) → tools → env/context →
  rules → transcript. Never interleave volatile content before a breakpoint.
- The system prompt is split at a **static/dynamic boundary marker**: pre-boundary text is
  byte-stable (global scope); post-boundary is session scope. Tools list is part of the prefix —
  tool set changes must append at the end, never reorder existing entries.
- Subagents inherit the parent's plan structure; child segments get their own breakpoints (each
  child's tools+system are a prefix worth caching for the child's lifetime).

### 2. Provider wire mapping (one adapter per style, no special cases)
| Provider style | Mechanism |
|---|---|
| Anthropic Messages | `cache_control {type:ephemeral, ttl, scope?}` on the last content block of each segment |
| OpenAI-style (incl. OpenRouter, Gateways) | `prompt_cache_key` (stable per session/agent) — and when the upstream is known to require explicit breakpoints (e.g. Anthropic-served via an OpenAI-style host), emit explicit breakpoints in the OpenAI wire shape instead of relying on top-level auto |
| Implicit-cache providers (e.g. Gemini, DeepSeek) | no-op marking; still emit the stable ordering + `prompt_cache_key`-equivalent session key where supported |
The mapping lives in **one place**: a `CacheAdapter` interface (`Plan → provider marks`) used by
both the main engine and the subagent runtime. `BodyTransform` special-casing is retired; the
OpenRouter-Anthropic case becomes an adapter decision keyed on `(style, base_url, model)`, kept
as data, not a function patch.

### 3. Snapshot / replay
- On first turn, record `prompt_snapshot`: system prompt blocks + tool descriptors + hash.
- Later turns replay the recorded blocks byte-identically (`from_snapshot`) so the provider
  prefix cache is never invalidated by nondeterministic re-rendering (map iteration, time-stamped
  env blocks, changing tool descriptions). Live-vs-recorded diffs are classified and logged; a
  hash mismatch logs `snapshot_mismatch` and falls back to live.
- Env/context updates must go **after** the cached prefix (in the first user message or late
  segments), never mutate the system prefix mid-session.

### 4. Effectiveness telemetry (the missing feedback loop)
- Parse and retain per-call `cache_read_input_tokens` / `cache_creation_input_tokens`
  (Anthropic), `prompt_tokens_details.cached_tokens` (OpenAI-style).
- Per-session counters surfaced in the status line / usage output: cached-token ratio,
  creation events, and **anomaly flags**: ratio < 50% after turn 3 on a cache-capable provider
  → warn "cache is not hitting: check breakpoint placement / provider support".
- `CachePlan` changes logged with turn number, so a plan churn (tool reorder, prompt edit)
  correlates with a creation spike.

### 5. Storage discipline
- Stored transcript is never mutated for caching; marks are applied at request-build time from
  the plan (same as today's rule, generalized).
- Multi-provider sessions: when the model switches, recompute the plan for the new adapter but
  keep segment IDs identical so resume-after-switch still hits where the provider caches.

## Acceptance
- Adapter table-driven tests: Anthropic (breakpoints at segment ends, TTLs), OpenAI-style
  (`prompt_cache_key`), explicit-breakpoint OpenAI-style upstream, implicit provider (no marks).
- Subagent client uses the same adapter (parity test — no uncached children).
- Snapshot replay byte-identical (hash test); env update lands after the prefix.
- Telemetry: cached/creation tokens recorded per call; anomaly warning reproducible in a test
  with a stubbed provider.
- `promptcache.go` special cases are retired into the adapter with behavioral tests proving
  parity (OpenRouter-Anthropic regression test must keep passing).

## Implementation notes (#15)
- **Code:** `core/server/cacheplan.go` (CachePlan), `cacheadapter.go` (CacheAdapter plus the rules table), `cachetel.go` (meter, anomalies, the `cache` query), `promptcache.go` (marking primitives), `promptwire.go` (context prepend and system split, now driven by the plan).
- **Segment order follows the wire:** tools, `system_static`, `system_session` (or `system`), `env_context`, `transcript_tail`. The Messages API sends tools before the system prompt.
- **Adapters:**
  - `anthropic`;
  - `openai-breakpoints` (OpenRouter + `anthropic/*`);
  - `openai-key` (api.openai.com and every other OpenAI-style host, as before);
  - `implicit` (DeepSeek, Gemini: no marks, no key);
  - `none`.
- **Main client:** the main client no longer sets toolnexus `PromptCache`; its adapter owns every mark and the key.
- **Snapshot/replay:**
  - The system prompt and context reuse #5's pinned prompt and snapshot (`.karya/prompts/<session>.json`). The plan hash is a function of it, so a resume after a restart sends the same prefix bytes under the same plan.
  - The tools array is fingerprinted per request. A change is logged as churn with the turn, and the tools are not replayed (toolnexus request 4).
- **Summary calls:** metered, not marked. A one-shot request would pay the cache write with no reader (toolnexus request 1).
