package server

import (
	"fmt"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestSystemToUserAnthropic(t *testing.T) {
	ev := tn.BeforeLLMEvent{Messages: []any{
		map[string]any{"role": "system", "content": "[Summary of earlier conversation]\nx"},
		map[string]any{"role": "user", "content": "next"},
	}}
	ov := systemToUser(tn.StyleAnthropic, ev, nil)
	if ov == nil || ov.Messages[0].(map[string]any)["role"] != "user" {
		t.Fatalf("summary not rewritten: %v", ov)
	}
	if ev.Messages[0].(map[string]any)["role"] != "system" {
		t.Fatal("input was mutated")
	}
	if got := systemToUser(tn.StyleOpenAI, ev, nil); got != nil {
		t.Fatalf("openai style must be untouched: %v", got)
	}
}

// Reproduces the 400 after compaction on an anthropic provider: the compactor
// writes its summary as a role:"system" message, the anthropic transcript has no
// leading system message, so the summary became messages[0] and Anthropic
// answered "use the top-level 'system' parameter". No request may carry a
// system-role message in "messages", on the compacting call or any later one
// (the summary is saved in the history).
func TestAnthropicNeverSendsSystemInMessagesAfterCompaction(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	const prefix = 6000
	hist := 0
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		if afterSummary {
			hist = 0
			return map[string]any{"input_tokens": 50, "cache_read_input_tokens": prefix, "cache_creation_input_tokens": 400, "output_tokens": 1}
		}
		if n == 1 {
			return map[string]any{"input_tokens": 50, "cache_read_input_tokens": 0, "cache_creation_input_tokens": prefix, "output_tokens": 1}
		}
		read := prefix + hist
		hist += 400
		return map[string]any{"input_tokens": 50, "cache_read_input_tokens": read, "cache_creation_input_tokens": 400, "output_tokens": 1}
	})
	p := Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: prefix + 1500, CompactFraction: 1}
	e, _, _ := newEngine(t, p)
	for i := 0; i < 8; i++ {
		runTurn(t, e, "s1", fmt.Sprintf("question %d about the layout", i))
	}
	summaries, main := 0, 0
	for i, b := range rec.get() {
		if b["stream"] != true {
			summaries++
			continue
		}
		main++
		msgs, _ := b["messages"].([]any)
		for j, m := range msgs {
			if mm, ok := m.(map[string]any); ok && mm["role"] == "system" {
				t.Errorf("request %d: messages[%d] has role system: %s", i, j, js(mm))
			}
		}
	}
	if summaries == 0 {
		t.Fatalf("no compaction happened in %d main calls; the test proves nothing", main)
	}
}
