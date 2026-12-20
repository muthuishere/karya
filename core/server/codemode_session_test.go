package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	cm "github.com/muthuishere/clicodemode/codemode"
	tn "github.com/muthuishere/toolnexus/golang"
)

// A server that connects after the session's first script is reachable as
// mcp.<server>.<tool> in the next one: the namespaces are defined again
// from the registry, with no script run to set them up.
func TestCodeModeLateMCPReachableWithoutPrelude(t *testing.T) {
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	if out, _ := runCode(t, e, ctx, cs, `typeof mcp.late`, false); !out.OK || out.Value != "undefined" {
		t.Fatalf("before = %+v", out)
	}
	late := []tn.Tool{{Name: "late_echo", Source: tn.SourceMCP, Description: "echo",
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
		Execute: func(a map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: "echo " + fmt.Sprint(a["text"])}, nil
		}}}
	e.tk.Load().Register(late...)
	e.cmAddMCP("late", late)
	out, _ := runCode(t, e, ctx, cs, `await mcp.late.echo({text: "hi"})`, false)
	if !out.OK || out.Value != "echo hi" {
		t.Fatalf("late call = %+v", out)
	}
}

// The turn's cancel stops a script REPL is waiting on, but not one that
// already went on in the background: Poll still collects it.
func TestCodeModeTurnCancelAndDetach(t *testing.T) {
	old := cmDetachAfter
	cmDetachAfter = 100 * time.Millisecond
	t.Cleanup(func() { cmDetachAfter = old })
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())

	attached, cancel := context.WithCancel(ctx)
	time.AfterFunc(30*time.Millisecond, cancel)
	if out, _ := runCode(t, e, attached, cs, `await tools.slow({})`, false); out.OK || out.Detached {
		t.Fatalf("a cancelled script went on: %+v", out)
	}

	turn, endTurn := context.WithCancel(ctx)
	out, _ := runCode(t, e, turn, cs, `await tools.slow({}); "late"`, false)
	if !out.Detached {
		t.Fatalf("not detached: %+v", out)
	}
	endTurn()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := cs.poll(ctx, out.Handle, time.Second)
		if strings.Contains(r.Output, `"late"`) {
			if sp.slow.Load() != 1 {
				t.Fatalf("slow calls = %d", sp.slow.Load())
			}
			return
		}
		if strings.Contains(r.Output, `"done":true`) {
			t.Fatalf("the detached script ended without its value: %s", r.Output)
		}
	}
	t.Fatal("the detached script never finished")
}

// The wait for a person (a permission prompt, a hook's ask) does not count
// toward a script's time limit: a slow approval must not trip a 1s timeout.
func TestCodeModePauseClockDuringAsk(t *testing.T) {
	withHooks(t, `{"hooks":{"PreToolUse":[{"matcher":"probe","hooks":[`+hookCmd(`echo '{"hookSpecificOutput":{"permissionDecision":"ask","permissionDecisionReason":"check probes"}}'`, "")+`]}]}}`)
	e, sp := cmEngine(t, nil)
	asks := 0
	ctx, cs := cmTurn(t, e, "s1", TurnHooks{Mode: ModeDefault, WaitFor: func(r tn.Request) (tn.Answer, error) {
		asks++
		time.Sleep(1200 * time.Millisecond)
		return tn.Answer{ID: r.ID, Ok: true, Data: map[string]any{"value": AllowOnce}}, nil
	}})
	r, err := e.runREPL(ctx, cs, "c1", `[await tools.spywrite({}), await tools.probe({n: 1})]`, false, time.Second)
	if err != nil || r.IsError {
		t.Fatalf("slow approvals tripped the timeout: %v %s", err, r.Output)
	}
	if asks != 2 || sp.write.Load() != 1 || sp.probe.Load() != 1 {
		t.Fatalf("asks=%d write=%d probe=%d", asks, sp.write.Load(), sp.probe.Load())
	}
}

// A server that goes away leaves the scripts: a call to it is a check
// error, and nothing runs.
func TestCodeModeUnregisteredOpIsCheckError(t *testing.T) {
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	runCode(t, e, ctx, cs, `1`, false)
	gone := []tn.Tool{{Name: "gone_ping", Source: tn.SourceMCP, Description: "ping",
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{}},
		Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: "pong"}, nil
		}}}
	e.tk.Load().Register(gone...)
	e.cmAddMCP("gone", gone)
	if out, _ := runCode(t, e, ctx, cs, `await mcp.gone.ping({})`, false); !out.OK || out.Value != "pong" {
		t.Fatalf("before = %+v", out)
	}
	e.cmDropMCP("gone")
	out, _ := runCode(t, e, ctx, cs, "await tools.probe({n: 1});\nawait mcp.gone.ping({})", false)
	if out.OK || out.Phase != "check" || len(out.Diagnostics) != 1 || out.Diagnostics[0].Kind != "unknown_op" || out.Diagnostics[0].Line != 2 {
		t.Fatalf("after = %+v", out)
	}
	if out, _ := runCode(t, e, ctx, cs, `typeof mcp.gone`, false); out.Value != "undefined" {
		t.Fatalf("the namespace still has the server: %+v", out)
	}
	if sp.probe.Load() != 0 {
		t.Fatal("a script with a removed op ran")
	}
}

// A session that starts in Code Mode gets the Code Mode section in its
// system prompt; one that starts on normal tools does not, and both share
// the same pinned prompt before it.
func TestCodeModeSystemPrompt(t *testing.T) {
	prov := &cmProvider{}
	e, _ := cmEngine(t, prov)
	var systems []string
	prov.onBody = func(body map[string]any) {
		msgs, _ := body["messages"].([]any)
		if len(msgs) > 0 {
			m, _ := msgs[0].(map[string]any)
			if m["role"] == "system" {
				s, _ := m["content"].(string)
				systems = append(systems, s)
			}
		}
	}
	turn := func(sid string) {
		ch, err := e.Stream(context.Background(), sid, "hi", bypass())
		if err != nil {
			t.Fatal(err)
		}
		for range ch {
		}
	}
	turn("20261124-000000-cccccccc")
	const plain = "20261124-000000-dddddddd"
	if _, err := e.CodeModeCommand(plain, "off"); err != nil {
		t.Fatal(err)
	}
	turn(plain)
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(systems) != 2 {
		t.Fatalf("system prompts: %d", len(systems))
	}
	code, normal := systems[0], systems[1]
	if !strings.Contains(code, "<code_mode>") || strings.Contains(normal, "<code_mode>") {
		t.Fatalf("code mode section: in code session %v, in normal session %v", strings.Contains(code, "<code_mode>"), strings.Contains(normal, "<code_mode>"))
	}
	if i := strings.Index(code, "<code_mode>"); !strings.HasPrefix(normal, strings.TrimSpace(code[:i])[:200]) {
		t.Fatal("the code mode section is not an addition to the same prompt")
	}
}

// /clear ends the session's scripts: the terminal's session_end query closes
// the script session (a running script stops, its variables go), and the
// session's next script starts in a fresh one.
func TestCodeModeSessionEndClosesScripts(t *testing.T) {
	old := cmDetachAfter
	cmDetachAfter = 50 * time.Millisecond
	t.Cleanup(func() { cmDetachAfter = old })
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	runCode(t, e, ctx, cs, `let kept = 1`, false)
	out, _ := runCode(t, e, ctx, cs, `await sleep(5000); await tools.probe({n: 1})`, false)
	if !out.Detached {
		t.Fatalf("not detached: %+v", out)
	}
	cs.mu.Lock()
	old1 := cs.s
	cs.mu.Unlock()
	srv := New("tok", nil)
	srv.SetEngine(e, nil)
	if _, err := querySessionEnd(srv, context.Background(), "s1", ""); err != nil {
		t.Fatal(err)
	}
	if r := old1.Run(ctx, `1`, cm.RunOptions{}); r.OK {
		t.Fatal("the old script session still runs scripts")
	}
	if out, _ := runCode(t, e, ctx, cs, `typeof kept`, false); !out.OK || out.Value != "undefined" {
		t.Fatalf("after the end = %+v", out)
	}
	time.Sleep(100 * time.Millisecond)
	if sp.probe.Load() != 0 {
		t.Fatal("the stopped script went on")
	}
	if cs.fails != 0 {
		t.Fatalf("the end counted as failures: %d", cs.fails)
	}
}

// /codemode reset forgets the scripts' variables but keeps the namespaces
// (they are session globals, not script bindings).
func TestCodeModeResetKeepsNamespaces(t *testing.T) {
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	runCode(t, e, ctx, cs, `let kept = 1`, false)
	cs.reset() // what /codemode reset does to the scripts
	out, _ := runCode(t, e, ctx, cs, `[typeof kept, await tools.probe({n: 2})]`, false)
	v, _ := out.Value.([]any)
	if !out.OK || len(v) != 2 || v[0] != "undefined" || v[1] != "probe 2" || sp.probe.Load() != 1 {
		t.Fatalf("after reset = %+v", out)
	}
}

// Op names keep the real tool and server names' case.
func TestCodeModeMixedCaseNames(t *testing.T) {
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	e.tk.Load().Register(tn.Tool{Name: "ReadNotes", Description: "notes", Hints: &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{}},
		Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: "notes"}, nil
		}})
	runCode(t, e, ctx, cs, `1`, false) // the script runtime exists; DocStore connects after
	gh := []tn.Tool{{Name: "DocStore_getIssue", Source: tn.SourceMCP, Description: "an issue",
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number"}}},
		Execute: func(a map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: fmt.Sprintf("issue %v", a["n"])}, nil
		}}}
	e.tk.Load().Register(gh...)
	e.cmAddMCP("DocStore", gh)
	out, _ := runCode(t, e, ctx, cs, `[await mcp.DocStore.getIssue({n: 7}), await tools.ReadNotes({})]`, false)
	v, _ := out.Value.([]any)
	if !out.OK || len(v) != 2 || v[0] != "issue 7" || v[1] != "notes" {
		t.Fatalf("out = %+v", out)
	}
	if out, _ := runCode(t, e, ctx, cs, `await mcp.docstore.getissue({n: 7})`, false); out.OK || out.Phase != "check" {
		t.Fatalf("a folded name still resolved: %+v", out)
	}
}

func TestCodeModeDryRunListsRawCalls(t *testing.T) {
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", TurnHooks{Mode: ModeDefault, WaitFor: func(r tn.Request) (tn.Answer, error) {
		return tn.Answer{ID: r.ID, Ok: true}, nil
	}})
	out, _ := runCode(t, e, ctx, cs, "await call(\"tools.probe\", {n: 1});\nawait ops.tools.spywrite({})", true)
	if !out.OK || len(out.Calls) != 2 {
		t.Fatalf("dry run = %+v", out)
	}
	if got := out.Calls[0].Tool + ":" + out.Calls[0].Verdict + " " + out.Calls[1].Tool + ":" + out.Calls[1].Verdict; got != "probe:allow spywrite:ask" {
		t.Fatalf("calls = %s (%+v)", got, out.Calls)
	}
	if sp.probe.Load() != 0 || sp.write.Load() != 0 {
		t.Fatal("a dry run fired")
	}
}
