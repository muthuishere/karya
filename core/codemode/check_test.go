package codemode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cm "github.com/muthuishere/clicodemode/codemode"
)

func engineOf(ops map[string]string) *cm.Engine {
	reg := cm.NewRegistry("test")
	for name, schema := range ops {
		reg.MustRegister(cm.Operation{Name: name, Description: name, InputSchema: json.RawMessage(schema),
			Handler: func(context.Context, map[string]any) (any, error) { return nil, nil }})
	}
	return cm.NewEngine(reg)
}

func TestAnalyzeFindsCallsAndProblems(t *testing.T) {
	eng := engineOf(map[string]string{
		"tools.read":       `{"type":"object","properties":{"file_path":{"type":"string"},"limit":{"type":"integer"}},"required":["file_path"],"additionalProperties":false}`,
		"mcp.gh.get_issue": `{"type":"object","properties":{"n":{"type":"number"}}}`,
		OpShell:            `{}`,
		OpDescribe:         `{}`,
	})
	src := "const p = \"a\";\nawait tools.read({file_path: p});\nawait mcp[\"gh\"].get_issue({n: 3});\nawait $`ls -la`;\ndescribe(\"tools\");\n" +
		"await call(\"tools.read\", {file_path: \"x\"});\nawait ops.mcp.gh.get_issue({n: 1});\nconsole.log(1)"
	calls, diags := Analyze(eng, src, nil)
	if len(diags) != 0 {
		t.Fatalf("diags = %+v", diags)
	}
	// Raw call() and ops.* are listed too; console.log is not an op.
	if len(calls) != 6 || calls[0].Op != "tools.read" || calls[0].Literal || calls[1].Op != "mcp.gh.get_issue" || !calls[1].Literal ||
		calls[2].Op != OpShell || calls[2].Args["command"] != "ls -la" || calls[3].Op != OpDescribe ||
		calls[4].Op != "tools.read" || calls[4].Args["file_path"] != "x" || calls[5].Op != "mcp.gh.get_issue" {
		t.Fatalf("calls = %+v", calls)
	}
	_, diags = Analyze(eng, "await tools.read({file_path: 1, limit: 2.5, extra: true})\nawait tools.raed({})\nawait skills.load({})\nawait call(\"tools.nope\", {})", nil)
	var msgs []string
	for _, d := range diags {
		msgs = append(msgs, d.Kind+" "+d.Message+" "+d.Hint)
	}
	all := strings.Join(msgs, "\n")
	for _, want := range []string{"file_path must be string", "limit must be integer", "extra is not an allowed property", `unknown_op unknown operation "tools.raed"`, `did you mean "tools.read"?`, `unknown operation "skills.load"`, "tools.nope"} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %q in:\n%s", want, all)
		}
	}
	if strings.Contains(all, "code operations") {
		t.Fatalf("a hint names the engine's own CLI:\n%s", all)
	}
	_, diags = Analyze(eng, "let x = (", nil)
	if len(diags) != 1 || diags[0].Kind != "syntax" || diags[0].Line != 1 || !strings.Contains(diags[0].Snippet, "^") {
		t.Fatalf("syntax diag = %+v", diags)
	}
	if _, diags = Analyze(eng, "await mcp.later.tool({x: 1})", func(op string) bool { return strings.HasPrefix(op, "mcp.") }); len(diags) != 0 {
		t.Fatalf("a lenient op was reported: %+v", diags)
	}
}

func TestShellCommandQuotesEachValue(t *testing.T) {
	cmd, err := ShellCommand([]string{"grep -n ", " ", " | head ", ""}, []any{"it's \"x\" $y", []any{"a b", "c"}, map[string]any{"raw": "-5"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `grep -n 'it'\''s "x" $y' 'a b' c | head -5`; cmd != want {
		t.Fatalf("got  %s\nwant %s", cmd, want)
	}
	if _, err := ShellCommand([]string{"x ", ""}, []any{map[string]any{"a": 1}}); err == nil {
		t.Fatal("an object was accepted as an argument")
	}
	if ShellQuote("") != "''" || ShellQuote("plain-1.go") != "plain-1.go" {
		t.Fatal("quote edge cases")
	}
}

func TestGlobalsAndSegment(t *testing.T) {
	if Segment("My Server!") != "My_Server_" || Segment("9lives") != "x9lives" || Segment("getIssue") != "getIssue" {
		t.Fatal("segment")
	}
	reg := cm.NewRegistry("test")
	var got []string
	echo := func(_ context.Context, a map[string]any) (any, error) {
		b, _ := json.Marshal(a)
		got = append(got, string(b))
		return "ok", nil
	}
	for _, op := range []string{"tools.read", "mcp.gh.get_issue", OpShell, OpDescribe} {
		reg.MustRegister(cm.Operation{Name: op, Description: op, Handler: echo})
	}
	eng := cm.NewEngine(reg)
	s := eng.NewSession(cm.SessionConfig{})
	defer s.Close()
	for name, v := range Globals(eng) {
		s.Define(name, v)
	}
	r := s.Run(context.Background(), "await tools.read({a: 1}); await mcp.gh.get_issue({n: 2}); await $`ls ${\"x y\"}`; await describe(\"tools\"); typeof skills", cm.RunOptions{})
	if !r.OK || r.Value != "object" {
		t.Fatalf("run = %+v", r)
	}
	want := []string{`{"a":1}`, `{"n":2}`, `{"strings":["ls ",""],"values":["x y"]}`, `{"name":"tools"}`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %v", got)
	}
}
