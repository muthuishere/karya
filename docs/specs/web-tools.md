# Spec: Web Tools (WebFetch + WebSearch)

Status: draft · Owner: core · Reference design: leading CLI agent runtime (RE-derived)
Karya constraint from Muthu: WebFetch must work via the **Playwright CLI**; WebSearch must use a
**free, Go-native search** path (no paid API dependency).

## Tool A: web_fetch
- Input: `{url, prompt, offset?}` — `offset` continues a prior read at the returned position.
- Output: `{bytes, code, code_text, result, duration_ms, url}`.
- Permission key is the **domain**: rules `web_fetch(domain:example.com)` allow/deny/ask;
  ask-dialog suggestions offer a domain allow rule for local settings.
- Disabling env: `KARYA_DISABLE_WEB_FETCH`.

### URL validation
Reject >2000-char URLs, URLs with credentials, and dotless hostnames ("web-fetch-dotless-host").
Upgrade `http:` → `https:`. Maintained preapproved-host allowlist (hostname-only + path-prefix
sets) bypasses prompting and the summarize step for known documentation hosts.

### Fetch pipeline (Playwright CLI transport per Muthu)
1. Invoke `playwright <url>` (or `playwright pdf`/`playwright pdf --doc` equivalents) to render and
   extract page text; capture HTTP status.
2. Convert HTML → markdown (Turndown-equivalent in Go: strip `style/script/noscript/iframe`,
   table rules, nesting limit; 1 MB input cap with truncation note; fall back to raw HTML).
3. Redirects: same-host followed recursively (max 10); **cross-host redirect is NOT followed** —
   return `{type:"redirect", original_url, redirect_url, status_code}` and instruct the model to
   re-call with the redirect URL.
4. HTTP errors render "HTTP <code> … body was not retrieved…" honoring `Retry-After`.
5. Domain blocklist preflight (optional, env-gated): a small HTTP check with cache (128 entries,
   5 min TTL); failure → `domain_check_failed`, never a retry loop.

### Prompt processing
- Default: truncate content to 100k chars, wrap as untrusted source data, run a **sub-LLM call**
  with the user's `prompt` over the markdown; empty answer → `web_fetch_apply_no_answer`.
- Raw-content path (for agents that want verbatim text): return content in an envelope capped at
  the result budget, with an 8k summarized tail for overflow and a "next offset" continuation.
- Binary content persisted to a local file and noted.

### Caching & dedup
- URL cache: 50 MB / 15 min TTL (env-overridable). Failure short-circuit: a URL that failed <5 min
  ago is refused with "Not fetched: failed Ns ago… a second fetch this soon nearly always fails
  the same way". Repeat same-URL+prompt call returns "Already fetched … use that earlier result".
- Results older than 1 h get a "page may have changed" note.

## Tool B: web_search
- Input: `{query, allowed_domains?, blocked_domains?}` (both domains → error: "Cannot specify
  both"); validation errors numbered; budget exhaustion returns a **soft result**, not an error.
- Budget: per-session cap (default 200 searches) with hourly refill (default 100/h), env-overridable;
  max 4 concurrent searches. Message when exhausted tells the model not to work around the limit
  via curl.
- **Execution (Karya-specific, free)**: Go-native search using a free engine/aggregator
  (e.g. DuckDuckGo HTML/lite endpoints or SearXNG-compatible JSON) implemented in `core/websearch`;
  no paid API. Normalize results to `{title, url, snippet}`; support allowed/blocked domain
  filtering client-side; timeouts + retry-once; optional provider interface so a paid backend can
  be plugged later without tool-schema changes.
- Output formatting: "Web search results for query: …" listing with a REMINDER line to cite
  sources; citation blocks (`search_result` with citations enabled) when snippets are present.
- Cost accounting: per-request search count surfaced in usage.

## Acceptance
- web_fetch: happy path via Playwright CLI, redirect-not-followed behavior, cache + dedup +
  failure short-circuit tests, domain rules enforced.
- web_search: free backend returns results; domain filters work; budget soft-refusal;
  provider interface swappable.

## Karya implementation (issue #9)
- Code: `core/webfetch` (validation, allowlist, transports, HTML→markdown, cache, prompt pass),
  `core/websearch` (Provider interface, DuckDuckGo HTML, SearXNG JSON, budget, filters, format),
  `core/server/webtools.go` (the two tools, the prompt-pass model, permission keys).
- **One search tool, one fetch tool.** The new `web_search` replaces the browser-only one;
  `web_fetch` replaces `web_open`. `core/browser` stays as a fallback for both.
- web_search backends, in order: SearXNG (`KARYA_SEARXNG_URL`), DuckDuckGo HTML over plain HTTP,
  then the same endpoint rendered by `playwright-cli` or the headless CDP browser (when installed),
  through `webfetch.BrowserGet`. Retry once per backend. Result URLs are data; reading one is a
  `web_fetch` on the checked HTTP path.
  Env: `KARYA_WEB_SEARCH_MAX` (200), `KARYA_WEB_SEARCH_PER_HOUR` (100), `KARYA_WEB_SEARCH_CONCURRENCY` (4).
- web_fetch transports, in order: `playwright-cli` (npm `@playwright/cli`; `KARYA_PLAYWRIGHT_CLI`
  overrides the path; one browser session per karyad, closed on exit), the headless CDP browser,
  plain HTTP. A missing or failing transport is skipped and named in a note on the result.
  The browser transports run only for the allowlist (`webfetch.BrowserAllowed`: the preapproved docs
  hosts plus the search endpoint); a browser load whose final URL, redirect target or any redirect
  hop leaves it is refused and its page dropped (#24). Every other URL goes through the checked HTTP
  transport (#21). No address check runs on the browser path; the allowlist is the boundary.
- Prompt pass: the calling session's model (HTTP providers only), or `KARYA_WEB_FETCH_MODEL`
  (`provider/model`) when it resolves. ACP/exec sessions, a missing prompt, an `offset`, or a
  preapproved docs host take the raw path (`<web_content … offset total>` envelope, 50k chars per
  read with the next offset).
- Permissions: `web_fetch` is not read-only, so default mode asks. Preapproved docs hosts run
  without asking. "always" is remembered per domain as `web_fetch(domain:<host>)` (leading `www.`
  dropped); `webfetch.Domain(args)` is the key a permission rule matcher should compare
  (the domain or a subdomain of it). The ask carries `rule` in its data.
- Env: `KARYA_WEB=off` (both), `KARYA_DISABLE_WEB_FETCH`, `KARYA_DISABLE_WEB_SEARCH`,
  `KARYA_WEB_FETCH_CACHE_MB` (50), `KARYA_WEB_FETCH_CACHE_TTL` (15m).
- Not done yet: the optional domain-blocklist preflight; the 8k summarized overflow tail (the raw
  path gives the next offset instead); `search_result` citation blocks and the usage counter
  (toolnexus request `docs/toolnexus-requests/search-result-blocks.md`).
