package server

import (
	"encoding/json"
)

// Wire marking primitives for the cache adapters (cacheadapter.go). Each
// writes copy-on-write: a touched message, block or tool is a copy, so the
// caller's history is never marked.

// openRouterHost is matched against the provider's base URL by the adapter
// rules (a var for tests).
var openRouterHost = "openrouter.ai"

func cacheMark(ttl string) map[string]any {
	m := map[string]any{"type": "ephemeral"}
	if ttl != "" {
		m["ttl"] = ttl
	}
	return m
}

// markOpenAIBreakpoints puts explicit breakpoints (the documented form for
// system and user content) on the system message, which with the tools is
// what every request shares, on the latest user message, which caches the
// history up to the current prompt, and on the last tool result after it, so
// a turn's next step reads what the earlier steps sent. That last mark takes
// the 5-minute lifetime: the next step follows at once, and a 1-hour write
// costs more.
func markOpenAIBreakpoints(body map[string]any, sysTTL string, sys bool, msgTTL string, msg bool) {
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return
	}
	var out []any
	mark := func(i int, ttl string) {
		m, ok := asMap(msgs[i])
		if !ok || !markLastText(m, ttl) {
			return
		}
		if out == nil {
			out = append([]any(nil), msgs...)
		}
		out[i] = m
	}
	if r, _ := roleOf(msgs[0]); r == "system" && sys {
		mark(0, sysTTL)
	}
	for i := len(msgs) - 1; i > 0 && msg; i-- {
		if r, _ := roleOf(msgs[i]); r == "user" {
			mark(i, msgTTL)
			break
		}
	}
	if last := len(msgs) - 1; msg && last > 0 {
		if r, _ := roleOf(msgs[last]); r == "tool" {
			mark(last, "")
		}
	}
	if out != nil {
		body["messages"] = out
	}
}

func roleOf(v any) (string, bool) {
	if m, ok := v.(map[string]any); ok {
		r, ok := m["role"].(string)
		return r, ok
	}
	m, ok := asMap(v)
	if !ok {
		return "", false
	}
	r, ok := m["role"].(string)
	return r, ok
}

// markLastText puts the breakpoint on m's last content part when it is text
// (a string becomes one text part). m must already be a copy.
func markLastText(m map[string]any, ttl string) bool {
	switch c := m["content"].(type) {
	case string:
		if c == "" {
			return false
		}
		m["content"] = []any{map[string]any{"type": "text", "text": c, "cache_control": cacheMark(ttl)}}
		return true
	case []any:
		if len(c) == 0 {
			return false
		}
		last, ok := asMap(c[len(c)-1])
		if !ok || last["type"] != "text" {
			return false
		}
		blocks := append([]any(nil), c...)
		last["cache_control"] = cacheMark(ttl)
		blocks[len(blocks)-1] = last
		m["content"] = blocks
		return true
	}
	return false
}

// markAnthropic marks the last tool, the system prompt and the last block of
// the last message, all with one lifetime (3 of the 4 breakpoints).
func markAnthropic(body map[string]any, ttl string) {
	markLastTool(body, ttl)
	markSystem(body, ttl)
	markLastMessage(body, ttl)
}

func markLastTool(body map[string]any, ttl string) {
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		if t, ok := asMap(tools[len(tools)-1]); ok {
			out := append([]any(nil), tools...)
			t["cache_control"] = cacheMark(ttl)
			out[len(out)-1] = t
			body["tools"] = out
		}
	}
}

func markSystem(body map[string]any, ttl string) {
	switch sys := body["system"].(type) {
	case string:
		if sys != "" {
			body["system"] = []any{map[string]any{"type": "text", "text": sys, "cache_control": cacheMark(ttl)}}
		}
	case []any:
		if len(sys) > 0 {
			if b, ok := asMap(sys[len(sys)-1]); ok {
				out := append([]any(nil), sys...)
				b["cache_control"] = cacheMark(ttl)
				out[len(out)-1] = b
				body["system"] = out
			}
		}
	}
}

func markLastMessage(body map[string]any, ttl string) {
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return
	}
	last, ok := asMap(msgs[len(msgs)-1])
	if !ok {
		return
	}
	switch c := last["content"].(type) {
	case string:
		if c == "" {
			return
		}
		last["content"] = []any{map[string]any{"type": "text", "text": c, "cache_control": cacheMark(ttl)}}
	case []any:
		if len(c) == 0 {
			return
		}
		blocks := append([]any(nil), c...)
		b, ok := asMap(blocks[len(blocks)-1])
		if !ok {
			return
		}
		b["cache_control"] = cacheMark(ttl)
		blocks[len(blocks)-1] = b
		last["content"] = blocks
	default:
		return
	}
	out := append([]any(nil), msgs...)
	out[len(out)-1] = last
	body["messages"] = out
}

// asMap is a shallow copy of v as a JSON object (typed values round-trip
// through JSON), so marking never writes into the caller's history.
func asMap(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		c := make(map[string]any, len(m)+1)
		for k, x := range m {
			c[k] = x
		}
		return c, true
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil, false
	}
	return m, true
}
