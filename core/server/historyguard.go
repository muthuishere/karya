package server

import (
	"fmt"
	"regexp"
	"strconv"

	tn "github.com/muthuishere/toolnexus/golang"
)

// validateHistory is a cheap pass over the messages about to be sent. It
// returns nil when nothing needs fixing (the request goes out byte for byte as
// before), otherwise a repaired copy and one note per repair. The stored
// history is never edited: the repair is redone on every send.
//
// Repairs, each of which a provider answers with a 400 that then repeats on
// every later turn:
//   - a tool_result whose tool_use is not earlier in the history
//   - a tool_use whose tool_result is not later in the history
//   - (anthropic) a first message that is not a user turn
//
// Messages left with no content are dropped.
func validateHistory(style tn.ClientStyle, msgs []any) ([]any, []string) {
	uses, results := map[string]int{}, map[string]int{}
	for i, m := range msgs {
		for _, b := range blocksOf(m) {
			id, _ := b["tool_use_id"].(string)
			switch b["type"] {
			case "tool_use":
				id, _ = b["id"].(string)
				if _, ok := uses[id]; !ok {
					uses[id] = i
				}
			case "tool_result":
				results[id] = i
			}
		}
	}
	var out []any
	var notes []string
	droppedResults, droppedUses := 0, 0
	for i, m := range msgs {
		mm, ok := m.(map[string]any)
		blocks, isList := []any(nil), false
		if ok {
			blocks, isList = mm["content"].([]any)
		}
		if !isList {
			out = append(out, m)
			continue
		}
		var kept []any
		for _, b := range blocks {
			if bm, ok := b.(map[string]any); ok {
				switch bm["type"] {
				case "tool_result":
					id, _ := bm["tool_use_id"].(string)
					if at, ok := uses[id]; !ok || at >= i {
						droppedResults++
						continue
					}
				case "tool_use":
					id, _ := bm["id"].(string)
					if at, ok := results[id]; !ok || at <= i {
						droppedUses++
						continue
					}
				}
			}
			kept = append(kept, b)
		}
		if len(kept) == len(blocks) {
			out = append(out, m)
			continue
		}
		if len(kept) == 0 {
			continue
		}
		cp := make(map[string]any, len(mm))
		for k, v := range mm {
			cp[k] = v
		}
		cp["content"] = kept
		out = append(out, cp)
	}
	if droppedResults > 0 {
		notes = append(notes, fmt.Sprintf("left out %d tool result(s) with no matching tool call", droppedResults))
	}
	if droppedUses > 0 {
		notes = append(notes, fmt.Sprintf("left out %d tool call(s) with no result", droppedUses))
	}
	if style == tn.StyleAnthropic {
		var pn []string
		out, pn = fixToolPairing(out)
		notes = append(notes, pn...)
	}
	if style == tn.StyleAnthropic {
		lead := 0
		for lead < len(out) {
			if mm, ok := out[lead].(map[string]any); ok && mm["role"] == "user" {
				break
			}
			lead++
		}
		if lead > 0 && lead < len(out) {
			out = out[lead:]
			notes = append(notes, fmt.Sprintf("left out %d leading message(s) before the first user message", lead))
		}
	}
	if len(notes) == 0 {
		return nil, nil
	}
	return out, notes
}

// fixToolPairing enforces what Anthropic checks beyond "a result exists":
// consecutive messages of one role are merged, and the user turn right after
// an assistant turn with tool_use blocks must start with a tool_result for
// each of them, before any other block. A prompt typed while a tool ran lands
// between the call and its (interrupted) result and breaks that:
// "tool_use ids were found without tool_result blocks immediately after".
//
//   - tool_results are moved to the front of that user turn, the text after them
//   - a tool_use with no result in that turn is left out
//   - a tool_result that is not for the assistant turn before it is left out
//
// It returns msgs itself and no notes when nothing needed fixing.
func fixToolPairing(msgs []any) ([]any, []string) {
	type run struct {
		role string
		idx  []int
	}
	var runs []run
	roleOf := func(m any) string { mm, _ := m.(map[string]any); r, _ := mm["role"].(string); return r }
	for i, m := range msgs {
		r := roleOf(m)
		if n := len(runs); n > 0 && runs[n-1].role == r {
			runs[n-1].idx = append(runs[n-1].idx, i)
		} else {
			runs = append(runs, run{r, []int{i}})
		}
	}
	// ids called by each assistant run, and what the user run after it holds
	callIDs := make([]map[string]bool, len(runs))
	for ri, rn := range runs {
		if rn.role != "assistant" {
			continue
		}
		for _, i := range rn.idx {
			for _, b := range blocksOf(msgs[i]) {
				if b["type"] == "tool_use" {
					id, _ := b["id"].(string)
					if callIDs[ri] == nil {
						callIDs[ri] = map[string]bool{}
					}
					callIDs[ri][id] = true
				}
			}
		}
	}
	answered := func(ri int) map[string]bool { // tool_result ids in the user run right after run ri
		have := map[string]bool{}
		if ri+1 < len(runs) && runs[ri+1].role == "user" {
			for _, i := range runs[ri+1].idx {
				for _, b := range blocksOf(msgs[i]) {
					if b["type"] == "tool_result" {
						id, _ := b["id"].(string)
						if id == "" {
							id, _ = b["tool_use_id"].(string)
						}
						have[id] = true
					}
				}
			}
		}
		return have
	}
	changed := false
	droppedUses, droppedResults, moved := 0, 0, 0
	var out []any
	for ri, rn := range runs {
		switch rn.role {
		case "assistant":
			have := answered(ri)
			for _, i := range rn.idx {
				mm, ok := msgs[i].(map[string]any)
				list, isList := []any(nil), false
				if ok {
					list, isList = mm["content"].([]any)
				}
				if !isList {
					out = append(out, msgs[i])
					continue
				}
				var kept []any
				for _, b := range list {
					if bm, ok := b.(map[string]any); ok && bm["type"] == "tool_use" {
						if id, _ := bm["id"].(string); !have[id] {
							droppedUses++
							continue
						}
					}
					kept = append(kept, b)
				}
				if len(kept) == len(list) {
					out = append(out, msgs[i])
					continue
				}
				changed = true
				if len(kept) > 0 {
					cp := make(map[string]any, len(mm))
					for k, v := range mm {
						cp[k] = v
					}
					cp["content"] = kept
					out = append(out, cp)
				}
			}
		case "user":
			allowed := map[string]bool{}
			if ri > 0 && runs[ri-1].role == "assistant" {
				allowed = callIDs[ri-1]
			}
			var results, others []any
			sawOther, interleaved := false, false
			var first map[string]any
			var text any // the last plain string
			for _, i := range rn.idx {
				mm, ok := msgs[i].(map[string]any)
				if !ok {
					others = append(others, msgs[i])
					continue
				}
				if first == nil {
					first = mm
				}
				switch c := mm["content"].(type) {
				case string:
					text = c
					others = append(others, map[string]any{"type": "text", "text": c})
					sawOther = true
				case []any:
					for _, b := range c {
						bm, ok := b.(map[string]any)
						if ok && bm["type"] == "tool_result" {
							id, _ := bm["tool_use_id"].(string)
							if !allowed[id] {
								droppedResults++
								changed = true
								continue
							}
							if sawOther {
								interleaved = true
							}
							results = append(results, b)
							continue
						}
						sawOther = true
						others = append(others, b)
					}
				}
			}
			if !interleaved && droppedResults == 0 {
				for _, i := range rn.idx {
					out = append(out, msgs[i])
				}
				continue
			}
			if interleaved {
				changed = true
				moved += len(results)
			}
			content := append(results, others...)
			if len(content) == 0 {
				continue
			}
			if len(rn.idx) == 1 && !interleaved { // only dropped results: keep the message's own shape
				cp := make(map[string]any, len(first))
				for k, v := range first {
					cp[k] = v
				}
				cp["content"] = content
				out = append(out, cp)
				continue
			}
			cp := make(map[string]any, len(first))
			for k, v := range first {
				cp[k] = v
			}
			cp["content"] = content
			if len(content) == 1 && text != nil { // stays a string: a lone text block marks a prompt that may carry images (imagemarks.go)
				cp["content"] = text
			}
			out = append(out, cp)
		default:
			for _, i := range rn.idx {
				out = append(out, msgs[i])
			}
		}
	}
	if !changed {
		return msgs, nil
	}
	var notes []string
	if moved > 0 {
		notes = append(notes, fmt.Sprintf("moved %d tool result(s) in front of text typed while the tool ran", moved))
	}
	if droppedUses > 0 {
		notes = append(notes, fmt.Sprintf("left out %d tool call(s) whose result is not in the next message", droppedUses))
	}
	if droppedResults > 0 {
		notes = append(notes, fmt.Sprintf("left out %d tool result(s) not answering the message before", droppedResults))
	}
	return out, notes
}

func blocksOf(m any) []map[string]any {
	mm, ok := m.(map[string]any)
	if !ok {
		return nil
	}
	list, _ := mm["content"].([]any)
	var out []map[string]any
	for _, b := range list {
		if bm, ok := b.(map[string]any); ok {
			out = append(out, bm)
		}
	}
	return out
}

// guardHistory applies validateHistory to the call about to be made, keeping
// whatever override compaction chose. Each distinct repair is logged once per
// session.
func (e *Toolnexus) guardHistory(session string, style tn.ClientStyle, ev tn.BeforeLLMEvent, ov *tn.LLMOverride) *tn.LLMOverride {
	msgs := ev.Messages
	if ov != nil && ov.Messages != nil {
		msgs = ov.Messages
	}
	fixed, notes := validateHistory(style, msgs)
	if fixed == nil {
		return ov
	}
	for _, n := range notes {
		if _, seen := e.guardSeen.LoadOrStore(session+"\x00"+n, struct{}{}); !seen {
			logf("%s: history check: %s", session, n)
		}
	}
	if ov == nil {
		return &tn.LLMOverride{Messages: fixed}
	}
	cp := *ov
	cp.Messages = fixed
	return &cp
}

var messageIndex = regexp.MustCompile(`messages\.(\d+)`)

// explainRejectedHistory turns a provider's "messages.N: ..." 400 into a plain
// line naming the message and the way out, or "" when the body names no
// message that is in the history.
func explainRejectedHistory(msgs []any, body string) string {
	m := messageIndex.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	n, _ := strconv.Atoi(m[1])
	if n < 0 || n >= len(msgs) {
		return ""
	}
	role, text := "message", ""
	if mm, ok := msgs[n].(map[string]any); ok {
		role, _ = mm["role"].(string)
		switch c := mm["content"].(type) {
		case string:
			text = c
		case []any:
			for _, b := range c {
				if bm, ok := b.(map[string]any); ok {
					if t, _ := bm["text"].(string); t != "" {
						text = t
						break
					}
					text, _ = bm["type"].(string)
				}
			}
		}
	}
	if r := []rune(text); len(r) > 80 {
		text = string(r[:80]) + "..."
	}
	return fmt.Sprintf("the saved history is rejected at message %d (%s: %q). Send /rewind to go back before it.", n, role, text)
}
