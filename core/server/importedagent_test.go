package server

import (
	"os"
	"path/filepath"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// "karya init" writes "tools: none" for an agent whose restriction leaves no
// Karya tool: it must get none, not all of them.
func TestAgentWithNoToolsGetsNone(t *testing.T) {
	f := filepath.Join(t.TempDir(), "a.md")
	if err := os.WriteFile(f, []byte("---\nname: a\ntools: none\n---\nDo.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ty, ok := parseAgentFile(f, []tn.Tool{{Name: "bash"}})
	if !ok || len(ty.Tools) != 0 {
		t.Fatalf("tools = %+v", ty.Tools)
	}
}
