package server

import "strings"

// Wire shaping from the session's pinned prompt, used by the cache adapters
// (cacheadapter.go), which own the order and the marks (CachePlan,
// cacheplan.go). On the wire only: stored history is never touched.
//   - Context (the session sections, when they are moved out of the system
//     prompt) goes in front of the first user message, byte-identical on
//     every request, so the prefix stays cacheable;
//   - Anthropic style: the system prompt is split at the static boundary
//     into two cached blocks, so a new session in the same folder reuses
//     the cached tools + static sections written by an earlier one.
//
// Anthropic allows 4 cache breakpoints: the last tool, the system prompt,
// the last message, and exactly one more: the static block or the context
// block (never both; buildPlan only splits when there is no context).

// prependContext puts ctx in front of the first user message's content. A
// string content stays a string (some OpenAI-style servers accept only
// that) unless mark is set; a block list gets a text block first. mark (nil
// = none) is the cache_control put on that block.
func prependContext(body map[string]any, ctx string, mark any) {
	msgs, ok := body["messages"].([]any)
	if !ok {
		return
	}
	for i, raw := range msgs {
		if r, _ := roleOf(raw); r != "user" {
			continue
		}
		m, ok := asMap(raw)
		if !ok {
			return
		}
		blk := map[string]any{"type": "text", "text": ctx}
		if mark != nil {
			blk["cache_control"] = mark
		}
		switch c := m["content"].(type) {
		case string:
			if mark != nil {
				m["content"] = []any{blk, map[string]any{"type": "text", "text": c}}
			} else {
				m["content"] = ctx + "\n\n" + c
			}
		case []any:
			m["content"] = append([]any{blk}, c...)
		default:
			return
		}
		out := append([]any(nil), msgs...)
		out[i] = m
		body["messages"] = out
		return
	}
}

// splitSystem turns Anthropic's system prompt into the static block and the
// session block, each with its mark (nil = unmarked). False when the body's
// system prompt is not the session's pinned one: it is left alone.
func splitSystem(body map[string]any, sp *sessPrompt, staticMark, sessMark any) bool {
	var text string
	switch sys := body["system"].(type) {
	case string:
		text = sys
	case []any:
		if len(sys) != 1 {
			return false
		}
		b, ok := asMap(sys[0])
		if !ok {
			return false
		}
		text, _ = b["text"].(string)
	default:
		return false
	}
	if !strings.HasPrefix(text, sp.System) || sp.Static <= 0 || sp.Static >= len(sp.System) {
		return false // not the pinned prompt (a summary call, say): leave it
	}
	body["system"] = systemBlocks(text, sp.Static, staticMark, sessMark)
	return true
}

// systemBlocks is the system prompt as its first static bytes and the rest: the
// pinned session part, and what a harness adds after it (Code Mode's note).
func systemBlocks(text string, static int, staticMark, sessMark any) []any {
	block := func(s string, mark any) map[string]any {
		b := map[string]any{"type": "text", "text": s}
		if mark != nil {
			b["cache_control"] = mark
		}
		return b
	}
	return []any{block(text[:static], staticMark), block(text[static:], sessMark)}
}

// splitSystemMessage is splitSystem for a style that carries the system
// prompt as the first message.
func splitSystemMessage(body map[string]any, sp *sessPrompt, staticMark, sessMark any) bool {
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) == 0 || sp.Static <= 0 || sp.Static >= len(sp.System) {
		return false
	}
	m, ok := asMap(msgs[0])
	if !ok || m["role"] != "system" {
		return false
	}
	text, _ := m["content"].(string)
	if !strings.HasPrefix(text, sp.System) {
		return false
	}
	m["content"] = systemBlocks(text, sp.Static, staticMark, sessMark)
	out := append([]any(nil), msgs...)
	out[0] = m
	body["messages"] = out
	return true
}
