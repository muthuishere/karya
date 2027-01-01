package server

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	tn "github.com/muthuishere/toolnexus/golang"
)

// Every tool result is capped before it enters the history: one grep over a
// folder holding a single-line 3 MB file returned the whole file, and no
// compaction could shrink one huge, recent message.
const (
	maxToolLine  = 2_000  // bytes kept of one line, marker included
	maxToolBytes = 50_000 // bytes kept of one result, note included
	capNoteRoom  = 300    // room kept for the "clipped" note
)

// capOutput clips each line longer than maxToolLine, then the whole text to
// limit bytes, keeping the head and a short tail with a note on what was
// dropped. ok=false: s was within both caps. A capped text is within them,
// so capping twice changes nothing.
func capOutput(s string, limit int) (string, bool) {
	clipped := false
	if !isCodeModeResult(s) { // one line of JSON; capParts clipped the lines inside it
		s, clipped = clipLines(s)
	}
	if len(s) <= limit {
		return s, clipped
	}
	return capTotal(s, limit), true
}

// clipLines clips each line longer than maxToolLine; ok=false: none was.
func clipLines(s string) (string, bool) {
	if len(s) <= maxToolLine {
		return s, false
	}
	clipped := false
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if len(l) <= maxToolLine {
			continue
		}
		mark := fmt.Sprintf("…[line clipped, %d chars]", utf8.RuneCountInString(l))
		lines[i] = cutAt(l, maxToolLine-len(mark)) + mark
		clipped = true
	}
	if !clipped {
		return s, false
	}
	return strings.Join(lines, "\n"), true
}

// capTotal keeps the head and a short tail of s, within limit bytes, with a
// note on what was dropped.
func capTotal(s string, limit int) string {
	tailLen := min(2_000, limit/10)
	headLen := limit - tailLen - capNoteRoom
	head := cutAt(s, headLen)
	if i := strings.LastIndexByte(head, '\n'); i > len(head)/2 { // end on a whole line
		head = head[:i+1]
	}
	t := len(s) - tailLen
	for t < len(s) && !utf8.RuneStart(s[t]) {
		t++
	}
	tail := s[t:]
	note := fmt.Sprintf("\n…[output clipped: %d of %d bytes dropped. Narrow the call to see the rest: a smaller limit, an include or path filter, or an offset.]\n",
		len(s)-len(head)-len(tail), len(s))
	return head + note + tail
}

// cutAt is s cut to at most n bytes, never inside a character.
func cutAt(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// capResult caps the result a tool call returns (ov's, when it has one),
// Output only: image and media parts, metadata and structured data are left
// as they are. Every AfterTool chain runs it: the main turn's, sub-agents'
// and hook agents'.
func capResult(ov *tn.ToolOverride, r tn.ToolResult) *tn.ToolOverride {
	if ov != nil && ov.Result != nil {
		r = *ov.Result
	}
	out, ok := capOutput(r.Output, maxToolBytes)
	if !ok {
		return ov
	}
	r.Output = out
	cp := tn.ToolOverride{Result: &r}
	if ov != nil {
		cp.Args = ov.Args
	}
	return &cp
}

// capHook is an AfterTool that only caps.
func capHook(_ context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
	return capResult(nil, ev.Result), nil
}

// historyBudget is the most one tool result may hold in a request to p:
// maxToolBytes, or less in a small window (its token count in bytes, about a
// quarter of it at 4 bytes a token).
func historyBudget(p Provider) int {
	return max(2_000, min(maxToolBytes, p.planWindow()))
}

// clipHistory caps the tool results already in a transcript to limit bytes
// each: results saved before the cap existed, or ones too big for a smaller
// window. Only text is cut (a tool message's content, the text of a
// tool_result block); image blocks are left as they are. The messages are
// copied, never changed in place. ok=false: nothing was over.
func clipHistory(msgs []any, limit int) ([]any, bool) {
	var out []any
	for i, m := range msgs {
		mm, _ := m.(map[string]any)
		var c any
		changed := false
		switch mm["role"] {
		case "tool":
			c, changed = clipContent(mm["content"], limit)
		case "user":
			if bs, ok := mm["content"].([]any); ok {
				var nb []any
				for j, b := range bs {
					bm, _ := b.(map[string]any)
					if bm["type"] != "tool_result" {
						continue
					}
					if bc, ok := clipContent(bm["content"], limit); ok {
						if nb == nil {
							nb = append([]any(nil), bs...)
						}
						nb[j] = withField(bm, "content", bc)
					}
				}
				c, changed = nb, nb != nil
			}
		}
		if !changed {
			continue
		}
		if out == nil {
			out = append([]any(nil), msgs...)
		}
		out[i] = withField(mm, "content", c)
	}
	if out == nil {
		return msgs, false
	}
	return out, true
}

// clipContent caps a string content, or the text blocks of a block list.
func clipContent(c any, limit int) (any, bool) {
	switch x := c.(type) {
	case string:
		return capOutput(x, limit)
	case []any:
		var out []any
		for i, b := range x {
			bm, _ := b.(map[string]any)
			s, ok := bm["text"].(string)
			if bm["type"] != "text" || !ok {
				continue
			}
			if t, ok := capOutput(s, limit); ok {
				if out == nil {
					out = append([]any(nil), x...)
				}
				out[i] = withField(bm, "text", t)
			}
		}
		if out != nil {
			return out, true
		}
	}
	return c, false
}

// withField is a copy of m with k set to v.
func withField(m map[string]any, k string, v any) map[string]any {
	cp := make(map[string]any, len(m))
	for a, b := range m {
		cp[a] = b
	}
	cp[k] = v
	return cp
}
