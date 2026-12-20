package server

import "testing"

func TestRespTextAndUsage(t *testing.T) {
	oa := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": " hi "}}},
		"usage": map[string]any{"prompt_tokens": 10.0, "completion_tokens": 2.0}}
	an := map[string]any{"content": []any{map[string]any{"type": "text", "text": "yo"}, map[string]any{"type": "tool_use"}},
		"usage": map[string]any{"input_tokens": 5.0, "output_tokens": 1.0, "cache_read_input_tokens": 100.0}}
	if respText(oa) != "hi" || respText(an) != "yo" {
		t.Fatal("text")
	}
	if u := respUsage(oa); u.PromptTokens != 10 || u.CompletionTokens != 2 {
		t.Fatalf("%+v", u)
	}
	if u := respUsage(an); u.PromptTokens != 5 || u.CacheReadTokens != 100 {
		t.Fatalf("%+v", u)
	}
	if respUsage(map[string]any{}) != nil {
		t.Fatal("no usage")
	}
}
