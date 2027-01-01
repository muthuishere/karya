package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The names other agents' tools use work in a script as they do in a direct
// call: in the check before the run and when the script runs.
func TestCodeModeAcceptsOtherAgentsArgumentNames(t *testing.T) {
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	f := filepath.Join(t.TempDir(), "a.txt")
	out, _ := runCode(t, e, ctx, cs, fmt.Sprintf(`const p = %q;
await tools.write({file_path: p, content: "one two two"});
await tools.edit({file_path: %q, old_string: "one", new_string: "1"});
const args = {file_path: p, old_string: "two", new_string: "2", replace_all: true};
await tools.edit(args);
await tools.read({file_path: p})`, f, f), false)
	b, _ := os.ReadFile(f)
	if !out.OK || string(b) != "1 2 2" {
		t.Fatalf("file = %q, out = %+v", b, out)
	}
}

// A backslash in a $ command reaches the shell as it was written.
func TestCodeModeShellTagKeepsBackslashes(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs a POSIX shell")
	}
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	out, _ := runCode(t, e, ctx, cs, "await $`printf '%s|' 'a\\nb' '\\bfmt\\b' ${'x\\\\d'} '\\${HOME}' '\\`'`", false)
	if want := "a\\nb|\\bfmt\\b|x\\d|${HOME}|`|"; !out.OK || !strings.Contains(fmt.Sprint(out.Value), want) {
		t.Fatalf("want %s in %+v", want, out)
	}
}

// The model sees all of an ordinary result: the cap on one line is for the
// lines inside it, not for the JSON around it.
func TestCodeModeResultIsNotClippedAsOneLine(t *testing.T) {
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	lines := `Array.from({length: 300}, (_, i) => "line " + i + " of the file").join("\n")`
	for _, code := range []string{"console.log(" + lines + ")", lines, "[" + lines + "]"} {
		_, r := runCode(t, e, ctx, cs, code, false)
		if ov := capResult(nil, r); ov != nil {
			r = *ov.Result
		}
		if !strings.Contains(r.Output, "line 299 of the file") || strings.Contains(r.Output, "clipped") {
			t.Fatalf("%s: %d bytes: ...%s", code, len(r.Output), r.Output[max(0, len(r.Output)-200):])
		}
	}
	// A huge single line is still clipped, and a huge text still fits the cap.
	for _, code := range []string{`console.log("x".repeat(3000000))`, `"x".repeat(3000000)`, `({a: ["x".repeat(3000000)]})`,
		`console.log("\"a\"\n".repeat(200000))`, `"\"a\"\n".repeat(200000)`} {
		_, r := runCode(t, e, ctx, cs, code, false) // runCode checks that it is still JSON
		if len(r.Output) > maxToolBytes {
			t.Fatalf("%s: %d bytes", code, len(r.Output))
		}
	}
}
