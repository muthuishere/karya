package code

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckExitCodes(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.js")
	os.WriteFile(good, []byte("const r = await tools.read({path: \"a.go\"});\nawait $`ls ${\"x y\"}`;\nawait mcp.any.thing({});\nr"), 0o644)
	bad := filepath.Join(dir, "bad.js")
	os.WriteFile(bad, []byte("await tools.raed({path: \"a\"})\nawait exec([\"rm\", \"-rf\", \"/\"])"), 0o644)
	syntax := "let x = ("

	var out, errb bytes.Buffer
	if c := run([]string{"check", good}, nil, &out, &errb); c != ExitOK {
		t.Fatalf("good: exit %d\n%s%s", c, out.String(), errb.String())
	}
	out.Reset()
	if c := run([]string{"check", bad}, nil, &out, &errb); c != ExitDiagnostics || !strings.Contains(out.String(), "tools.read") || !strings.Contains(out.String(), "not permitted") {
		t.Fatalf("bad: exit %d\n%s", c, out.String())
	}
	out.Reset()
	if c := run([]string{"check", "-", "--json"}, strings.NewReader(syntax), &out, &errb); c != ExitDiagnostics {
		t.Fatalf("stdin syntax: exit %d", c)
	}
	var j struct {
		OK          bool
		Diagnostics []struct{ Line, Col int; Kind string }
	}
	if err := json.Unmarshal(out.Bytes(), &j); err != nil || j.OK || j.Diagnostics[0].Kind != "syntax" {
		t.Fatalf("json = %s (%v)", out.String(), err)
	}
	for _, args := range [][]string{{}, {"check"}, {"check", filepath.Join(dir, "missing.js")}, {"ops", "extra"}, {"nope"}} {
		if c := run(args, nil, &out, &errb); c != ExitUsage {
			t.Fatalf("%v: exit %d, want usage", args, c)
		}
	}
}

func TestOpsListsNamespaces(t *testing.T) {
	var out, errb bytes.Buffer
	if c := run([]string{"ops", "--json"}, nil, &out, &errb); c != ExitOK {
		t.Fatalf("exit %d", c)
	}
	var ops []struct{ Name string }
	if err := json.Unmarshal(out.Bytes(), &ops); err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, o := range ops {
		have[o.Name] = true
	}
	for _, want := range []string{"tools.read", "tools.bash", "tools.task", "skills.search", "agent.run", "web.fetch", "shell.run", "meta.describe"} {
		if !have[want] {
			t.Fatalf("ops lack %s: %v", want, have)
		}
	}
}
