package server

import (
	"os"
	"path/filepath"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func builtin(t *testing.T, root, name string) tn.Tool {
	t.Helper()
	for _, b := range tn.SelectBuiltins(tn.BuiltinsConfig{BaseDir: root}) {
		if b.Name == name {
			return fixTool(b, root)
		}
	}
	t.Fatalf("no builtin %s", name)
	return tn.Tool{}
}

// The model writes "\n"; a CRLF file is changed all the same, and every line
// keeps its CRLF. Files with other line ends are treated as before.
func TestEditsKeepLineEnds(t *testing.T) {
	const patch = "*** Begin Patch\n*** Update File: f.txt\n@@\n one\n-two\n+2\n+2b\n three\n*** End Patch\n"
	for _, c := range []struct {
		name, tool, before, after string
		args                      map[string]any
	}{
		{"edit two lines", "edit", "one\r\ntwo\r\nthree\r\n", "one\r\n2\r\n2b\r\nthree\r\n",
			map[string]any{"path": "f.txt", "oldString": "two\nthree", "newString": "2\n2b\nthree"}},
		{"edit adds a line", "edit", "one\r\ntwo\r\n", "one\r\n2\r\n2b\r\n",
			map[string]any{"path": "f.txt", "oldString": "two", "newString": "2\n2b"}},
		{"edit asked with CRLF", "edit", "one\r\ntwo\r\n", "1\r\n2\r\n",
			map[string]any{"path": "f.txt", "oldString": "one\r\ntwo", "newString": "1\r\n2"}},
		{"edit LF", "edit", "one\ntwo\n", "1\n2\n", map[string]any{"path": "f.txt", "oldString": "one\ntwo", "newString": "1\n2"}},
		{"edit mixed", "edit", "one\r\ntwo\nthree\n", "one\r\n2\n3\n", map[string]any{"path": "f.txt", "oldString": "two\nthree", "newString": "2\n3"}},
		{"patch CRLF", "apply_patch", "one\r\ntwo\r\nthree\r\n", "one\r\n2\r\n2b\r\nthree\r\n", map[string]any{"patchText": patch}},
		{"patch LF", "apply_patch", "one\ntwo\nthree\n", "one\n2\n2b\nthree\n", map[string]any{"patchText": patch}},
		{"patch removes the last line", "apply_patch", "one\r\ntwo\r\n", "one\r\n",
			map[string]any{"patchText": "*** Begin Patch\n*** Update File: f.txt\n@@\n one\n-two\n*** End Patch\n"}},
		{"patch appends", "apply_patch", "one\r\n", "one\r\ntwo\r\nthree",
			map[string]any{"patchText": "*** Begin Patch\n*** Update File: f.txt\n@@\n+two\n+three\n*** End Patch\n"}},
		{"patch CRLF text", "apply_patch", "one\r\ntwo\r\nthree\r\n", "one\r\n2\r\n2b\r\nthree\r\n",
			map[string]any{"patchText": toCRLF(patch)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			f := filepath.Join(root, "f.txt")
			if err := os.WriteFile(f, []byte(c.before), 0o644); err != nil {
				t.Fatal(err)
			}
			asked := len(c.args)
			res, err := builtin(t, root, c.tool).Execute(c.args, nil)
			if err != nil || res.IsError {
				t.Fatalf("%v %s", err, res.Output)
			}
			got, _ := os.ReadFile(f)
			want := c.after
			if string(got) != want {
				t.Errorf("file %q, want %q", got, want)
			}
			if len(c.args) != asked || (c.tool == "edit" && c.name == "edit two lines" && c.args["oldString"] != "two\nthree") {
				t.Errorf("the caller's arguments changed: %q", c.args)
			}
		})
	}
}
