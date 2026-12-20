# Toolnexus request: search results as citable content blocks (Go first)

From Karya, against `github.com/muthuishere/toolnexus/golang` v0.28.0, for `web_search`
(docs/specs/web-tools.md, issue #9).

## Need

Karya's `web_search` returns `{title, url, snippet}` hits. Today it can only send them as the
tool result's `Output` text (a numbered markdown list plus a reminder to cite sources), with the
hits in `ToolResult.Structured`. Anthropic's Messages API accepts `search_result` content blocks
inside a `tool_result` (`{"type":"search_result","source":url,"title":…,"content":[{"type":"text","text":snippet}],"citations":{"enabled":true}}`),
and the model then returns citations tied to those blocks. `ContentPart` has no such type, so
Karya cannot send them.

## Request

1. A `ContentPart` type `"search_result"` (fields: `URL` as source, `Name` as title, `Text` as the
   snippet), built with e.g. `tn.SearchResultPart(url, title, snippet)`.
2. The Anthropic style serialises these parts inside the `tool_result` content with citations
   enabled; every other style (OpenAI, Google, ACP) falls back to `Output` text, which Karya keeps
   filled, so nothing changes for them.
3. Citations the model returns on text blocks surface on the assistant event (e.g. a
   `Citations []Citation{URL, Title, CitedText}` field), so Karya can show sources in the terminal.

## Also useful (lower priority)

- A per-turn counter in usage (`Usage.ServerToolUse["web_search_requests"]`-style), so the
  `web_search_requests` count Karya puts in `ToolResult.Metadata` can reach the usage frame
  without Karya summing metadata itself.
