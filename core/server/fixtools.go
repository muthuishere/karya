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
		t = longBash(t)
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
// ends the "\r" they have in the file. Everything else stays as written.
//
// The last line of a hunk gets none: it may be the last of the file, with no
// line end, and where it has one, that "\r" stays in the file. A context line
// can be last in the text to find and not in the text to put there, or the
// other way round, so each hunk is written as all its old lines, then all its
// new ones.
func crlfPatch(patch, root string) string {
	var out, before, after []string
	block := func(sign string, lines []string) {
		for i, l := range lines {
			if i < len(lines)-1 {
				l += "\r"
			}
			out = append(out, sign+l)
		}
	}
	endHunk := func() {
		block("-", before)
		block("+", after)
		before, after = nil, nil
	}
	crlf := false
	for _, raw := range strings.Split(patch, "\n") {
		l := strings.TrimSuffix(raw, "\r")
		m := patchFileRe.FindStringSubmatch(l)
		switch {
		case m != nil || strings.TrimSpace(l) == "*** End Patch":
			endHunk()
			crlf = m != nil && strings.HasPrefix(l, "*** Update") && isCRLF(searchDir(root, map[string]any{"path": strings.TrimSpace(m[1])}))
			out = append(out, raw)
		case !crlf:
			out = append(out, raw)
		case strings.HasPrefix(l, "@@"):
			endHunk()
			out = append(out, raw)
		case strings.HasPrefix(l, "-"):
			before = append(before, l[1:])
		case strings.HasPrefix(l, "+"):
			after = append(after, l[1:])
		default:
			l = strings.TrimPrefix(l, " ")
			before, after = append(before, l), append(after, l)
		}
	}
	endHunk()
	return strings.Join(out, "\n")
}
