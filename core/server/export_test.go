package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

// /export writes the conversation (prompt, tool call, result, reply) as
// Markdown in the folder and never the system prompt.
func TestQueryExportWritesMarkdown(t *testing.T) {
	h := start(t, reply{tool: "glob", args: `{"pattern":"*.go"}`}, reply{texts: []string{"all ", "done"}})
	c := h.dial(t)
	if f := c.query("export", "", ""); !f.IsError {
		t.Fatalf("export with no session: %+v, want an error", f)
	}
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "list go files"})
	frames := c.until(wire.KindDone)
	session := frames[len(frames)-1].Session

	f := c.query("export", session, "")
	want := filepath.Join(h.root, "karya-session-"+shortID(session)+".md")
	if f.IsError || !strings.Contains(f.Output, want) || !strings.Contains(f.Output, "messages") {
		t.Fatalf("export: %+v, want the path %s and a message count", f, want)
	}
	b, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	md := string(b)
	for _, s := range []string{"# list go files", session, "## User", "## Assistant", "**Tool call** `glob`", `{"pattern":"*.go"}`, "**Result**", "all done"} {
		if !strings.Contains(md, s) {
			t.Errorf("export lacks %q:\n%s", s, md)
		}
	}
	if strings.Contains(md, "You are") {
		t.Errorf("export holds the system prompt:\n%s", md)
	}

	if f := c.query("export", session, "out/notes.md"); f.IsError {
		t.Fatalf("export to a path: %+v", f)
	}
	if _, err := os.Stat(filepath.Join(h.root, "out", "notes.md")); err != nil {
		t.Fatal(err)
	}
}
