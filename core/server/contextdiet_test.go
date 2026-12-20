package server

import (
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestIssue41ReReadDedupe(t *testing.T) {
	d := &contextDiet{}
	body := strings.Repeat("func example() {}\n", 30) // >256 bytes
	ev := tn.AfterToolEvent{
		Name: "read",
		Args: map[string]any{"file_path": "core/server/engine.go", "offset": 1, "limit": 50},
	}

	// First read passes through untouched.
	if got := d.dedupeReadResult("s1", ev, tn.ToolResult{Output: body}); got != nil {
		t.Fatalf("first read should not be deduped: %+v", got)
	}

	// Second identical read in the same session returns a compact pointer.
	got := d.dedupeReadResult("s1", ev, tn.ToolResult{Output: body})
	if got == nil {
		t.Fatal("second identical read should be deduped")
	}
	if !strings.Contains(got.Output, "unchanged re-read of core/server/engine.go") || len(got.Output) >= len(body) {
		t.Fatalf("unexpected dedupe output: %q", got.Output)
	}
	if d.dedupedReads != 1 || d.savedBytes <= 0 {
		t.Fatalf("expected telemetry update, got reads=%d saved=%d", d.dedupedReads, d.savedBytes)
	}

	// Modified file content is NOT deduped and updates the cache.
	modified := body + "// edited\n"
	if got := d.dedupeReadResult("s1", ev, tn.ToolResult{Output: modified}); got != nil {
		t.Fatalf("modified read should not be deduped: %+v", got)
	}
	if got := d.dedupeReadResult("s1", ev, tn.ToolResult{Output: modified}); got == nil {
		t.Fatal("subsequent identical read of modified file should be deduped")
	}

	// Different session is isolated.
	if got := d.dedupeReadResult("s2", ev, tn.ToolResult{Output: modified}); got != nil {
		t.Fatalf("different session should not be deduped: %+v", got)
	}
}

func TestIssue41ImageAgingCopyOnWrite(t *testing.T) {
	oldImg := map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AAAA"}}
	recentImg := map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,BBBB"}}

	msgs := []any{
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "turn 1"}, oldImg}},
		map[string]any{"role": "assistant", "content": "ok 1"},
		map[string]any{"role": "user", "content": "turn 2"},
		map[string]any{"role": "assistant", "content": "ok 2"},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "turn 3"}, recentImg}},
	}

	out, aged := ageOldImages(msgs, 2)
	if aged != 1 {
		t.Fatalf("aged = %d, want 1", aged)
	}
	// Turn 1 image replaced with placeholder.
	firstBlocks := out[0].(map[string]any)["content"].([]any)
	if firstBlocks[1].(map[string]any)["type"] != "text" || !strings.Contains(firstBlocks[1].(map[string]any)["text"].(string), "image aged out") {
		t.Fatalf("expected aged placeholder in turn 1, got %+v", firstBlocks[1])
	}
	// Turn 3 (recent) image preserved.
	lastBlocks := out[4].(map[string]any)["content"].([]any)
	if lastBlocks[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("recent image should be preserved, got %+v", lastBlocks[1])
	}
	// Original slice not mutated (rewind-safe).
	origFirst := msgs[0].(map[string]any)["content"].([]any)
	if origFirst[1].(map[string]any)["type"] != "image" {
		t.Fatal("original message slice was mutated in place")
	}
}
