package server

import "testing"

// A harness that adds a note after the pinned system prompt (Code Mode) still
// gets the static part as its own cached block; another prompt is left whole.
func TestSystemSplitsWithATextAddedAfterIt(t *testing.T) {
	sp := &sessPrompt{System: "STATICSESSION", Static: 6}
	body := func(s string) map[string]any {
		return map[string]any{"messages": []any{map[string]any{"role": "system", "content": s}}}
	}
	b := body("STATICSESSION<note>")
	if !splitSystemMessage(b, sp, cacheMark("1h"), cacheMark("1h")) {
		t.Fatal("not split")
	}
	c := b["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(c) != 2 || c[0].(map[string]any)["text"] != "STATIC" || c[1].(map[string]any)["text"] != "SESSION<note>" {
		t.Fatalf("blocks = %s", js(c))
	}
	if splitSystemMessage(body("Summarise this."), sp, nil, nil) {
		t.Fatal("another prompt was split")
	}
}
