package server

// The saved conversation a client gets when it attaches to resume a session.
// It is display only: saved tool calls are sent as text, so nothing runs or
// asks again.
//
// The session's replay buffer holds what happened since this process ran its
// first turn there, so the history is what was saved before that turn
// (session.past), and the two never repeat each other.

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/muthuishere/karya/core/wire"
)

const (
	pastPrompts  = 10       // newest prompts shown
	pastLines    = 60       // newest lines shown
	pastBytes    = 48 << 10 // and no more text than this
	pastTextMax  = 4000     // runes of one message
	pastToolMax  = 120      // runes of one tool call
	pastEarlier  = "(earlier messages are not shown; /export writes the whole session)"
	pastEvicted  = "(some later output is no longer held by the server and is not shown)"
	pastSummaryd = "(earlier conversation was summarized)"
)

// historian is a Sessions that can read a transcript.
type historian interface {
	History(id string) ([]any, error)
}

// savedPast is the end of id's saved conversation, as lines.
func (s *Server) savedPast(id string) []wire.Line {
	h, ok := s.Sessions.(historian)
	if !ok {
		return nil
	}
	hist, err := h.History(id)
	if err != nil {
		logf("history: session %s: %v", id, err)
		return []wire.Line{{Role: "note", Text: "(the saved conversation could not be read: see the server log)"}}
	}
	return pastOf(hist)
}

// keepPast fixes what is history before this process first adds to it.
func (s *Server) keepPast(ss *session) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if !ss.pastSet {
		ss.past, ss.pastSet = s.savedPast(ss.id), true
	}
}

// pastLocked is the history to send with attached; caller holds ss.mu.
func (s *Server) pastLocked(ss *session) []wire.Line {
	if !ss.pastSet { // no turn here yet: the saved transcript is all there is
		return s.savedPast(ss.id)
	}
	if ss.evicted > 0 {
		return append(slices.Clip(ss.past), wire.Line{Role: "note", Text: pastEvicted})
	}
	return ss.past
}

// pastOf renders the end of a history (either provider dialect), reading from
// the newest message so a long one costs no more than a short one.
func pastOf(hist []any) []wire.Line {
	var out []wire.Line // newest first
	prompts, size, i := 0, 0, len(hist)-1
	for ; i >= 0 && prompts < pastPrompts && len(out) < pastLines && size < pastBytes; i-- {
		lines := pastMessage(hist[i])
		for j := len(lines) - 1; j >= 0; j-- {
			if lines[j].Role == "user" {
				prompts++
			}
			size += len(lines[j].Text)
			out = append(out, lines[j])
		}
	}
	cut := i >= 0 && slices.ContainsFunc(hist[:i+1], func(m any) bool { return len(pastMessage(m)) > 0 })
	if len(out) > pastLines {
		out, cut = out[:pastLines], true
	}
	if cut {
		out = append(out, wire.Line{Role: "note", Text: pastEarlier})
	}
	slices.Reverse(out)
	return out
}

// pastMessage is one saved message as lines: none for a system prompt, a tool
// result or a harness's own note.
func pastMessage(m any) []wire.Line {
	mm, ok := m.(map[string]any)
	if !ok {
		return nil
	}
	var out []wire.Line
	text := func(role string) {
		t := strings.TrimSpace(promptText(mm))
		if r := []rune(t); len(r) > pastTextMax {
			t = string(r[:pastTextMax]) + "…"
		}
		if t != "" {
			out = append(out, wire.Line{Role: role, Text: t})
		}
	}
	switch mm["role"] {
	case "system":
		if strings.HasPrefix(promptText(mm), summaryHead) {
			out = append(out, wire.Line{Role: "note", Text: pastSummaryd})
		}
	case "user":
		switch {
		case isHarnessNote(mm) || isToolResultMsg(mm):
		case strings.HasPrefix(promptText(mm), summaryHead):
			out = append(out, wire.Line{Role: "note", Text: pastSummaryd})
		default:
			text("user")
		}
	case "assistant":
		text("assistant")
		for _, b := range blocksOf(mm) { // Anthropic style
			if b["type"] == "tool_use" || b["type"] == "server_tool_use" {
				name, _ := b["name"].(string)
				out = append(out, pastCall(name, b["input"]))
			}
		}
		calls, _ := mm["tool_calls"].([]any) // OpenAI style
		for _, c := range calls {
			cm, _ := c.(map[string]any)
			fn, _ := cm["function"].(map[string]any)
			name, _ := fn["name"].(string)
			out = append(out, pastCall(name, fn["arguments"]))
		}
	}
	return out
}

// pastCall is a saved tool call: its name and its most telling argument.
func pastCall(name string, args any) wire.Line {
	m, _ := args.(map[string]any)
	s, ok := args.(string) // OpenAI sends the arguments as a JSON string
	if ok {
		json.Unmarshal([]byte(s), &m)
	}
	sum := ""
	for _, k := range []string{"command", "path", "file_path", "filePath", "pattern", "url"} {
		if v, ok := m[k].(string); ok && v != "" {
			sum = v
			break
		}
	}
	if sum == "" && len(m) > 0 {
		b, _ := json.Marshal(m)
		sum = string(b)
	}
	return wire.Line{Role: "tool", Text: oneLine(strings.TrimSpace(name+" "+sum), pastToolMax)}
}
