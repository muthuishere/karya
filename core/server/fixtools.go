package server

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/shell"
)

// fixTool adapts a builtin that writes files or runs commands to what is on
// disk and on this machine. root is the session folder.
//
//   - edit and apply_patch compare text exactly. The model is shown lines, and
//     writes "\n", so a change of two lines never matched in a CRLF file, and
//     one that did match left mixed line ends.
//   - bash on Windows is cmd.exe /c, which needs its quotes kept (shell.Escape).
func fixTool(t tn.Tool, root string) tn.Tool {
	var fix func(args map[string]any)
	switch t.Name {
	case "edit":
		fix = func(args map[string]any) {
			if p, _ := args["path"].(string); p == "" || !isCRLF(filepath.Clean(searchDir(root, args))) {
				return
			}
			for _, k := range []string{"oldString", "newString"} {
				if s, ok := args[k].(string); ok {
					args[k] = toCRLF(s)
				}
			}
		}
	case "apply_patch":
		fix = func(args map[string]any) {
			if s, ok := args["patchText"].(string); ok {
				args["patchText"] = crlfPatch(s, root)
			}
		}
	case "bash":
		if runtime.GOOS != "windows" {
			return t
		}
		fix = func(args map[string]any) {
			if s, ok := args["command"].(string); ok {
				args["command"] = shell.Escape(s)
			}
		}
	default:
		return t
	}
	run := t.Execute
	t.Execute = func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		args = maps.Clone(args) // the caller still shows what the model asked for
		if args != nil {
			fix(args)
		}
		return run(args, tc)
	}
	return t
}

// isCRLF reports whether every line of the file ends in CRLF. Files with
// mixed line ends are left to exact matching.
func isCRLF(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	n := strings.Count(string(b), "\r\n")
	return n > 0 && n == strings.Count(string(b), "\n")
}

func toCRLF(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

// crlfPatch gives the lines of each Update section whose file has CRLF line
// ends the "\r" they have in the file.
func crlfPatch(patch, root string) string {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	crlf := false
	old := 0 // lines of the current hunk that must be in the file
	last := -1
	endHunk := func() { // an append: its last line gets no line end, so no "\r" either
		if crlf && last >= 0 && old == 0 {
			lines[last] = strings.TrimSuffix(lines[last], "\r")
		}
		old, last = 0, -1
	}
	for i, l := range lines {
		if strings.HasPrefix(l, "*** ") {
			endHunk()
			crlf = false
			if p, ok := strings.CutPrefix(l, "*** Update File: "); ok {
				crlf = isCRLF(searchDir(root, map[string]any{"path": strings.TrimSpace(p)}))
			}
			continue
		}
		if strings.HasPrefix(l, "@@") {
			endHunk()
			continue
		}
		if crlf {
			lines[i] += "\r"
			last = i
			if !strings.HasPrefix(l, "+") {
				old++
			}
		}
	}
	endHunk()
	return strings.Join(lines, "\n")
}
