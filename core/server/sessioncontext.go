package server

import (
	"fmt"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// session_context is a sub-agent's way to read the conversation it was
// started from. A sub-agent begins with only the prompt the main agent
// wrote; when that prompt leaves something out (what the user asked, a
// decision, a path), it pulls what it needs instead of guessing, and the
// main agent does not have to paste the conversation into every prompt.

const sessionContextName = "session_context"

// Sizes: an overview stays small; a message read by number comes whole up
// to a cap; no answer is larger than a tool result should be.
const (
	ctxOverviewTail = 8
	ctxClipShort    = 600
	ctxClipFull     = 6000
	ctxMaxOutput    = 16000
	ctxMaxCount     = 20
)

const sessionContextSoul = "\nThe conversation that led to your task is not in your context. If the task needs something it does not say (what the user asked for, a decision already made, a file already looked at), call session_context to read it instead of guessing."

func (e *Toolnexus) sessionContextTool() tn.Tool {
	return tn.Tool{
		Name: sessionContextName,
		Description: "Read the conversation between the user and the main agent that started you. " +
			"No arguments: every request the user made and the latest messages, numbered. " +
			"query: only the messages containing that text. from (and count): those messages in full.",
		InputSchema: tn.JSONSchema{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "Text to look for (case-insensitive)"},
			"from":  map[string]any{"type": "number", "description": "Message number to start reading at"},
			"count": map[string]any{"type": "number", "description": "How many messages to read from there (default 5, at most 20)"},
		}},
		Source: tn.SourceBuiltin,
		Hints:  &tn.ToolHints{ReadOnly: true},
		// A sub-agent's calls are answered by its parent turn (subagent.go
		// childOptionsAs), which knows the conversation. This runs only
		// when there is no such turn.
		Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: noSessionContext}, nil
		},
	}
}

const noSessionContext = "There is no earlier conversation to read: the task prompt is all there is."

// sessionContextFor answers a session_context call for the turn ti: the
// turn in flight, or what is saved once it has ended (a background thread
// outlives the turn that started it).
func (e *Toolnexus) sessionContextFor(ti *turnInfo, args map[string]any) tn.ToolResult {
	var msgs []any
	live := ti.live.Load()
	if live != nil {
		msgs = *live
	}
	// Not while it runs: a turn that compacted itself has fewer messages than
	// the older ones still saved.
	if (live == nil || ti.over.Load()) && e.store != nil && ti.session != "" {
		if saved, err := e.store.Get(ti.session); err == nil && len(saved) > 0 {
			msgs = saved
		}
	}
	if len(msgs) == 0 {
		return tn.ToolResult{Output: noSessionContext}
	}
	query, _ := args["query"].(string)
	from, _ := args["from"].(float64)
	count, _ := args["count"].(float64)
	return tn.ToolResult{Output: sessionContext(msgs, strings.TrimSpace(query), int(from), int(count))}
}

// ctxMsg is one message as a sub-agent reads it.
type ctxMsg struct {
	n    int // 1-based, system messages not counted
	user bool
	text string // "[user] ..." lines, as renderTranscript writes them
}

func contextMessages(msgs []any) []ctxMsg {
	var out []ctxMsg
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		role, _ := m["role"].(string)
		if role == "system" {
			continue
		}
		text := strings.TrimRight(renderTranscript([]any{raw}), "\n")
		if text == "" {
			continue
		}
		out = append(out, ctxMsg{n: len(out) + 1, user: role == "user" && strings.HasPrefix(text, "[user]"), text: text})
	}
	return out
}

func sessionContext(msgs []any, query string, from, count int) string {
	all := contextMessages(msgs)
	var b strings.Builder
	add := func(m ctxMsg, limit int) bool {
		line := fmt.Sprintf("#%d %s\n", m.n, clip(m.text, limit))
		if b.Len()+len(line) > ctxMaxOutput {
			fmt.Fprintf(&b, "[cut here: read on with from=%d]\n", m.n)
			return false
		}
		b.WriteString(line)
		return true
	}
	switch {
	case from > 0:
		if count <= 0 {
			count = 5
		}
		count = min(count, ctxMaxCount)
		if from > len(all) {
			return fmt.Sprintf("There are only %d messages.", len(all))
		}
		for _, m := range all[from-1 : min(len(all), from-1+count)] {
			if !add(m, ctxClipFull) {
				break
			}
		}
	case query != "":
		q, hits := strings.ToLower(query), 0
		for _, m := range all {
			if strings.Contains(strings.ToLower(m.text), q) {
				hits++
				if !add(m, ctxClipShort) {
					break
				}
			}
		}
		if hits == 0 {
			return fmt.Sprintf("No message of %d contains %q. Call with no arguments for an overview.", len(all), query)
		}
	default:
		fmt.Fprintf(&b, "%d messages. What the user asked:\n", len(all))
		tail := max(0, len(all)-ctxOverviewTail)
		for _, m := range all[:tail] {
			if m.user && !add(m, ctxClipShort) {
				break
			}
		}
		b.WriteString("Latest messages:\n")
		for _, m := range all[tail:] {
			if !add(m, ctxClipShort) {
				break
			}
		}
	}
	b.WriteString("Read any message in full with from=<number>.")
	return b.String()
}
