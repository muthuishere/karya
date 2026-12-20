package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

func TestNormalizeArgsAliases(t *testing.T) {
	got := normalizeArgs("write", map[string]any{"file_path": "a.txt", "content": "x"})
	if got == nil || got["path"] != "a.txt" || got["file_path"] != nil || got["content"] != "x" {
		t.Fatalf("write: %v", got)
	}
	got = normalizeArgs("edit", map[string]any{"file_path": "a", "old_string": "o", "new_string": "n"})
	if got["path"] != "a" || got["oldString"] != "o" || got["newString"] != "n" {
		t.Fatalf("edit: %v", got)
	}
	// the real name wins; nothing to do means nil (args untouched)
	if got := normalizeArgs("write", map[string]any{"path": "p", "file_path": "q", "content": "x"}); got["path"] != "p" || got["file_path"] != nil {
		t.Errorf("canonical path must win and the stray alias go: %v", got)
	}
	if normalizeArgs("write", map[string]any{"path": "p", "content": "x"}) != nil {
		t.Error("a correct call must be left alone")
	}
	if normalizeArgs("bash", map[string]any{"command": "ls"}) != nil {
		t.Error("unrelated tool changed")
	}
	// inside call_tool
	in := map[string]any{"name": "write", "arguments": map[string]any{"file_path": "z", "content": "c"}}
	got = normalizeArgs("call_tool", in)
	if inner, _ := got["arguments"].(map[string]any); inner["path"] != "z" {
		t.Fatalf("call_tool: %v", got)
	}
}

// The case from the report: the model says file_path; the write must succeed.
func TestWriteWithFilePathAliasWorks(t *testing.T) {
	h := start(t, reply{tool: "write", args: `{"file_path":"alias.txt","content":"hello"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "write it", Mode: "bypass"})
	frames := c.until(wire.KindDone)
	if res := toolResult(frames); res == nil || res.IsError {
		t.Fatalf("tool result = %+v", res)
	}
	b, err := os.ReadFile(filepath.Join(h.root, "alias.txt"))
	if err != nil || string(b) != "hello" {
		t.Fatalf("file: %q %v", b, err)
	}
}
