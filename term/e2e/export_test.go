//go:build !windows

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// karya export writes the newest session as Markdown: the prompt, the tool
// call and the reply are in the file.
func TestExportWritesTheSessionAsMarkdown(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		if c.afterTool() {
			return reply{text: "REPLY-EXPORT-77 done."}
		}
		return reply{calls: []toolCall{{name: "glob", args: map[string]any{"pattern": "*.exportme"}}}}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "PROMPT-EXPORT-31 find files")
	mustOK(t, r)

	cmd := exec.Command(e.bin, "export", "--dir", dir, "--session", r.Session, "out.md")
	cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL=fake/m1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("karya export: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "out.md")
	if !strings.Contains(string(out), path) {
		t.Errorf("output %q does not name %s", out, path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"PROMPT-EXPORT-31", "REPLY-EXPORT-77", "**Tool call** `glob`", "*.exportme", r.Session} {
		if !strings.Contains(string(b), s) {
			t.Errorf("export lacks %q:\n%s", s, b)
		}
	}
}
