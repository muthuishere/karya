package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/codemode"
	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
)

// cmProvider is a scripted OpenAI-style endpoint for Code Mode tests: each
// streaming request takes the next reply (then plain "done" text) and the
// tool names each request advertised are recorded.
type cmProvider struct {
	mu      sync.Mutex
	replies []reply
	tools   [][]string
	onBody  func(body map[string]any) // each streaming request's body, under mu
}

func (p *cmProvider) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		var names []string
		ts, _ := body["tools"].([]any)
		for _, x := range ts {
			m, _ := x.(map[string]any)
			f, _ := m["function"].(map[string]any)
			n, _ := f["name"].(string)
			names = append(names, n)
		}
		p.mu.Lock()
		rp := reply{texts: []string{"done"}}
		if body["stream"] == true {
			p.tools = append(p.tools, names)
			if p.onBody != nil {
				p.onBody(body)
			}
			if len(p.replies) > 0 {
				rp, p.replies = p.replies[0], p.replies[1:]
			}
		}
		p.mu.Unlock()
		if body["stream"] != true {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"summary"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if rp.tool != "" {
			args, _ := json.Marshal(rp.args)
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-%d\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", time.Now().UnixNano(), rp.tool, args)
		}
		for _, tx := range rp.texts {
			b, _ := json.Marshal(tx)
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\n", b)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// spies are test tools a script calls; each counts its calls.
type spies struct{ probe, write, slow, echo atomic.Int32 }

// cmEngine is an engine with Code Mode switched on by the environment, a
// HOME of its own and the spy tools registered.
func cmEngine(t *testing.T, prov *cmProvider) (*Toolnexus, *spies) {
	t.Helper()
	t.Setenv("KARYA_WEB", "off")
	if os.Getenv("HOME") == realHome {
		home := t.TempDir()
		t.Setenv("HOME", home)
		pol := hooks.PolicyPath
		hooks.PolicyPath = func() string { return filepath.Join(home, "no-policy.json") }
		t.Cleanup(func() { hooks.PolicyPath = pol })
	}
	t.Setenv("KARYA_CODE_MODE", "on")
	t.Setenv("KARYA_SETTINGS", "")
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	if prov == nil {
		prov = &cmProvider{}
	}
	srv := prov.serve(t)
	root := t.TempDir()
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	e, err := NewToolnexus(context.Background(), root, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(); st.Close() })
	sp := &spies{}
	e.tk.Load().Register(
		tn.Tool{Name: "probe", Description: "a read-only spy", Hints: &tn.ToolHints{ReadOnly: true},
			InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number"}}, "required": []any{"n"}},
			Execute: func(a map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
				sp.probe.Add(1)
				return tn.ToolResult{Output: fmt.Sprintf("probe %v", a["n"])}, nil
			}},
		tn.Tool{Name: "spywrite", Description: "a spy that changes things (no hints: asks)",
			InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{}},
			Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
				sp.write.Add(1)
				return tn.ToolResult{Output: "written"}, nil
			}},
		tn.Tool{Name: "slow", Description: "a slow read-only spy", Hints: &tn.ToolHints{ReadOnly: true},
			InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{}},
			Execute: func(_ map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
				select {
				case <-time.After(400 * time.Millisecond):
				case <-tc.Ctx.Done():
					return tn.ToolResult{}, tc.Ctx.Err()
				}
				sp.slow.Add(1)
				return tn.ToolResult{Output: "slow done"}, nil
			}},
	)
	return e, sp
}

// cmTurn sets session up as Stream does for a turn and returns its context.
func cmTurn(t *testing.T, e *Toolnexus, session string, h TurnHooks) (context.Context, *cmSession) {
	t.Helper()
	ctx := context.Background()
	sc, err := e.client(ctx, session, h.Mode)
	if err != nil {
		t.Fatal(err)
	}
	if !sc.code {
		t.Fatal("client is not in code mode")
	}
	ti := &turnInfo{h: h, p: sc.p, session: session, gate: e.toolGate(session, sc.p, h)}
	ctx = context.WithValue(ctx, turnKey{}, ti)
	hk := e.hooks(ctx, session, sc.p, h)
	sc.mu.Lock()
	sc.cur, sc.ask, sc.mode = hk, h.WaitFor, h.Mode
	sc.mu.Unlock()
	return ctx, e.cmFor(session)
}

func runCode(t *testing.T, e *Toolnexus, ctx context.Context, cs *cmSession, code string, dry bool) (replOut, tn.ToolResult) {
	t.Helper()
	r, err := e.runREPL(ctx, cs, "call-x", code, dry, 0)
	if err != nil {
		t.Fatalf("REPL error: %v", err)
	}
	var out replOut
	if err := json.Unmarshal([]byte(r.Output), &out); err != nil {
		t.Fatalf("REPL output is not JSON: %v\n%s", err, r.Output)
	}
	return out, r
}

func bypass() TurnHooks { return TurnHooks{Mode: ModeBypass} }

func TestCodeModeInvalidScriptCallsNothing(t *testing.T) {
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	for _, code := range []string{
		"await tools.probe({n: 1});\nawait tools.probe({n: 2}", // syntax
		"await tools.probe({n: 1});\nawait tools.prob({n: 2})",  // unknown op
		"await tools.probe({n: 1});\nawait tools.probe({n: \"x\"})", // literal of the wrong type
		"await tools.probe({n: 1});\nawait tools.probe({})",         // missing required
	} {
		out, r := runCode(t, e, ctx, cs, code, false)
		if out.OK || out.Phase != "check" || len(out.Diagnostics) == 0 || !r.IsError {
			t.Fatalf("%q: %+v", code, out)
		}
		d := out.Diagnostics[0]
		if d.Line != 2 || d.Snippet == "" {
			t.Fatalf("%q: diagnostic %+v", code, d)
		}
	}
	if n := sp.probe.Load(); n != 0 {
		t.Fatalf("an invalid script made %d tool calls", n)
	}
	out, _ := runCode(t, e, ctx, cs, `await tools.prob({n: 1})`, false)
	if !strings.Contains(out.Diagnostics[0].Hint, "tools.probe") {
		t.Fatalf("no did-you-mean: %+v", out.Diagnostics)
	}
}

func TestCodeModeVariablesPersist(t *testing.T) {
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	runCode(t, e, ctx, cs, `let total = await tools.probe({n: 1})`, false)
	runCode(t, e, ctx, cs, `total = total + "|" + await tools.probe({n: 2}); function twice(s) { return s + s }`, false)
	out, _ := runCode(t, e, ctx, cs, `twice(total)`, false)
	if !out.OK || out.Value != "probe 1|probe 2probe 1|probe 2" {
		t.Fatalf("third call = %+v", out)
	}
	if sp.probe.Load() != 2 {
		t.Fatalf("probe calls = %d", sp.probe.Load())
	}
}

func TestCodeModeDenialIsCatchable(t *testing.T) {
	e, sp := cmEngine(t, nil)
	asks := 0
	ctx, cs := cmTurn(t, e, "s1", TurnHooks{Mode: ModeDefault, WaitFor: func(r tn.Request) (tn.Answer, error) {
		asks++
		return tn.Answer{ID: r.ID, Ok: false}, nil
	}})
	out, _ := runCode(t, e, ctx, cs, `
const log = [];
try { await tools.spywrite({}) } catch (e) { log.push("refused: " + e.message) }
log.push(await tools.probe({n: 7}));
log`, false)
	v, _ := out.Value.([]any)
	if !out.OK || len(v) != 2 || !strings.Contains(fmt.Sprint(v[0]), "Permission denied") || v[1] != "probe 7" {
		t.Fatalf("out = %+v", out)
	}
	if asks != 1 || sp.write.Load() != 0 || sp.probe.Load() != 1 {
		t.Fatalf("asks=%d write=%d probe=%d", asks, sp.write.Load(), sp.probe.Load())
	}
	// An uncaught refusal fails the script but is not the model's fault.
	for i := 0; i < 4; i++ {
		out, _ = runCode(t, e, ctx, cs, `await tools.spywrite({})`, false)
		if out.OK {
			t.Fatal("uncaught refusal succeeded")
		}
	}
	if cs.fails != 0 || cs.fellBack {
		t.Fatalf("refusals counted as failures: fails=%d fellBack=%v", cs.fails, cs.fellBack)
	}
}

func TestCodeModeHooksFireInsideScripts(t *testing.T) {
	withHooks(t, `{"hooks":{"PreToolUse":[`+
		`{"matcher":"spywrite","hooks":[`+hookCmd(`echo '{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"no spy writes"}}'`, "")+`]},`+
		`{"matcher":"probe","hooks":[`+hookCmd(`echo '{"hookSpecificOutput":{"permissionDecision":"ask","permissionDecisionReason":"check probes"}}'`, "")+`]}]}}`)
	e, sp := cmEngine(t, nil)
	var asked []string
	ctx, cs := cmTurn(t, e, "s1", TurnHooks{Mode: ModeDefault, WaitFor: func(r tn.Request) (tn.Answer, error) {
		asked = append(asked, r.Prompt)
		return tn.Answer{ID: r.ID, Ok: true, Data: map[string]any{"value": AllowOnce}}, nil
	}})
	out, _ := runCode(t, e, ctx, cs, `
let denied = "";
try { await tools.spywrite({}) } catch (e) { denied = e.message }
[denied, await tools.probe({n: 3})]`, false)
	v, _ := out.Value.([]any)
	if !out.OK || len(v) != 2 || !strings.Contains(fmt.Sprint(v[0]), "no spy writes") || v[1] != "probe 3" {
		t.Fatalf("out = %+v", out)
	}
	if sp.write.Load() != 0 {
		t.Fatal("hook deny did not stop the call")
	}
	if len(asked) != 1 || !strings.Contains(asked[0], "check probes") {
		t.Fatalf("hook ask did not reach the user: %q", asked)
	}
}

func TestCodeModeLateMCPCallableNotAdvertised(t *testing.T) {
	prov := &cmProvider{replies: []reply{
		{tool: ToolREPL, args: `{"code":"await tools.probe({n: 5})"}`},
		{texts: []string{"first done"}},
		{tool: ToolREPL, args: `{"code":"await mcp.late.echo({text: \"hi\"})"}`},
		{texts: []string{"second done"}},
	}}
	e, sp := cmEngine(t, prov)
	var echo atomic.Int32
	drain := func(prompt string) []tn.StreamEvent {
		ch, err := e.Stream(context.Background(), "s1", prompt, bypass())
		if err != nil {
			t.Fatal(err)
		}
		var evs []tn.StreamEvent
		for ev := range ch {
			evs = append(evs, ev)
		}
		return evs
	}
	drain("first")
	// A server connects after the session's scripts started.
	late := []tn.Tool{{Name: "late_echo", Source: tn.SourceMCP, Description: "echo",
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
		Execute: func(a map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			echo.Add(1)
			return tn.ToolResult{Output: "echo " + fmt.Sprint(a["text"])}, nil
		}}}
	e.tk.Load().Register(late...)
	e.cmAddMCP("late", late)
	evs := drain("second")
	var res string
	for _, ev := range evs {
		if ev.Type == "tool_result" && ev.Name == ToolREPL {
			res = ev.Output
		}
	}
	if sp.probe.Load() != 1 || echo.Load() != 1 || !strings.Contains(res, "echo hi") {
		t.Fatalf("probe=%d echo=%d result=%q", sp.probe.Load(), echo.Load(), res)
	}
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.tools) < 4 {
		t.Fatalf("requests = %d", len(prov.tools))
	}
	for i, names := range prov.tools {
		if strings.Join(names, ",") != ToolREPL+","+ToolPoll {
			t.Fatalf("request %d advertised %v", i, names)
		}
	}
}

func TestCodeModeDetachAndPoll(t *testing.T) {
	old := cmDetachAfter
	cmDetachAfter = 100 * time.Millisecond
	t.Cleanup(func() { cmDetachAfter = old })
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	out, _ := runCode(t, e, ctx, cs, `console.log("starting"); const r = await tools.slow({}); r + "!"`, false)
	if !out.Detached || out.Handle == 0 || len(out.Console) != 1 {
		t.Fatalf("not detached: %+v", out)
	}
	var got []string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := cs.poll(ctx, out.Handle, time.Second)
		var p struct {
			Events []struct{ Kind, Text string; Value any }
			Done   bool
		}
		json.Unmarshal([]byte(r.Output), &p)
		for _, ev := range p.Events {
			got = append(got, ev.Kind+":"+fmt.Sprint(ev.Value))
		}
		if p.Done {
			break
		}
	}
	if sp.slow.Load() != 1 || !strings.Contains(strings.Join(got, " "), "result:slow done!") {
		t.Fatalf("poll events = %v", got)
	}
}

func TestCodeModeShellTagQuotesValues(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs a POSIX shell")
	}
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	out, _ := runCode(t, e, ctx, cs, "const v = `a b 'c' \"d\" $HOME; x`;\nawait $`printf '[%s]' ${v} ${[\"e f\", \"g\"]}`", false)
	if !out.OK || !strings.Contains(fmt.Sprint(out.Value), `[a b 'c' "d" $HOME; x][e f][g]`) {
		t.Fatalf("out = %+v", out)
	}
}

func TestCodeModeDryRunFiresNothing(t *testing.T) {
	e, sp := cmEngine(t, nil)
	asks := 0
	ctx, cs := cmTurn(t, e, "s1", TurnHooks{Mode: ModeDefault, WaitFor: func(r tn.Request) (tn.Answer, error) {
		asks++
		return tn.Answer{ID: r.ID, Ok: true}, nil
	}})
	out, _ := runCode(t, e, ctx, cs, "await tools.spywrite({});\nconst p = await tools.probe({n: 1});\nawait $`echo hi`;\nawait tools.probe({n: p.length})", true)
	if !out.OK || len(out.Calls) != 4 {
		t.Fatalf("dry run = %+v", out)
	}
	want := []string{"spywrite:ask", "probe:allow", "bash:ask", "probe:allow"}
	for i, c := range out.Calls {
		if got := c.Tool + ":" + c.Verdict; got != want[i] {
			t.Fatalf("call %d = %s, want %s (%+v)", i, got, want[i], out.Calls)
		}
	}
	if out.Calls[3].Literal {
		t.Fatal("a call with a run-time argument is marked literal")
	}
	if asks != 0 || sp.write.Load() != 0 || sp.probe.Load() != 0 {
		t.Fatalf("dry run fired: asks=%d write=%d probe=%d", asks, sp.write.Load(), sp.probe.Load())
	}
}

func TestCodeModeFallsBackAfterThreeFailures(t *testing.T) {
	var fell []string
	codeModeFellBack = func(session, ref string) { fell = append(fell, session+" "+ref) }
	t.Cleanup(func() { codeModeFellBack = nil })
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	if _, ok := e.cmToolkit(cs).Get("read"); ok {
		t.Fatal("the code mode toolkit has normal tools")
	}
	for i := 1; i <= 3; i++ {
		out, _ := runCode(t, e, ctx, cs, "let x = (", false)
		if i < 3 && out.Note != "" {
			t.Fatalf("fell back after %d failures", i)
		}
		if i == 3 && !strings.Contains(out.Note, "Code Mode is now off") {
			t.Fatalf("no fallback note after 3 failures: %+v", out)
		}
	}
	if !cs.fellBack || len(fell) != 1 {
		t.Fatalf("fellBack=%v hook=%v", cs.fellBack, fell)
	}
	if _, ok := cs.tk.Get("read"); !ok {
		t.Fatal("normal tools did not join the session's toolkit")
	}
	p, _ := e.ProviderFor("s1")
	if on, _ := e.codeModeFor("s1", p); on {
		t.Fatal("session still in code mode")
	}
	if r := codemode.LoadRecord(cmRecordPath())["fake"]; r.Fallbacks != 1 {
		t.Fatalf("record = %+v", r)
	}
	// A success in between resets the count.
	cs2ctx, cs2 := cmTurn(t, e, "s2", bypass())
	runCode(t, e, cs2ctx, cs2, "let y = (", false)
	runCode(t, e, cs2ctx, cs2, "let y = (", false)
	runCode(t, e, cs2ctx, cs2, "1", false)
	runCode(t, e, cs2ctx, cs2, "let y = (", false)
	if cs2.fellBack || cs2.fails != 1 {
		t.Fatalf("fails=%d fellBack=%v", cs2.fails, cs2.fellBack)
	}
}

func TestCodeModeAutoModelAndReset(t *testing.T) {
	e, _ := cmEngine(t, nil)
	for i := 0; i < codemode.AutoOffAfter; i++ {
		codemode.AddFallback(cmRecordPath(), "fake", "2026-11-24")
	}
	p, _ := e.ProviderFor("20261124-000000-aaaaaaaa")
	if on, why := e.codeModeFor("20261124-000000-aaaaaaaa", p); on {
		t.Fatalf("model with %d fallbacks started in code mode: %s", codemode.AutoOffAfter, why)
	}
	out, err := e.CodeModeCommand("20261124-000000-aaaaaaaa", "reset")
	if err != nil || !strings.HasPrefix(out, "code mode: on") {
		t.Fatalf("reset: %q %v", out, err)
	}
	if r := codemode.LoadRecord(cmRecordPath()); len(r) != 0 {
		t.Fatalf("record not cleared: %+v", r)
	}
	out, _ = e.CodeModeCommand("20261124-000000-aaaaaaaa", "off")
	if !strings.HasPrefix(out, "code mode: off") {
		t.Fatalf("off: %q", out)
	}
}

func TestCodeModeProjectConfigCannotEnable(t *testing.T) {
	e, _ := cmEngine(t, nil)
	t.Setenv("KARYA_CODE_MODE", "")
	os.MkdirAll(filepath.Join(e.root, ".karya"), 0o755)
	os.WriteFile(filepath.Join(e.root, ".karya", "karya.json"), []byte(`{"code_mode":{"enabled":true}}`), 0o644)
	p, _ := e.ProviderFor("s1")
	if on, why := e.codeModeFor("s1", p); on {
		t.Fatalf("folder config switched code mode on: %s", why)
	}
	home, _ := os.UserHomeDir()
	os.MkdirAll(filepath.Join(home, ".karya"), 0o755)
	os.WriteFile(filepath.Join(home, ".karya", "karya.json"), []byte(`{"code_mode":{"enabled":true}}`), 0o644)
	if on, why := e.codeModeFor("s1", p); !on {
		t.Fatalf("user config did not switch it on: %s", why)
	}
}

func TestCodeModeIgnoredByOwnToolProviders(t *testing.T) {
	e, _ := cmEngine(t, nil)
	for _, p := range []Provider{{Ref: "agent/acp", ACP: []string{"agent", "acp"}}, {Ref: "agy/default", Exec: []string{"agy", "-p"}}} {
		if on, _ := e.codeModeFor("s1", p); on {
			t.Fatalf("%s got code mode", p.Ref)
		}
		yes := true
		e.cmFor("s1").override = &yes
		if on, _ := e.codeModeFor("s1", p); on {
			t.Fatalf("%s got code mode from /codemode on", p.Ref)
		}
		e.cmFor("s1").override = nil
	}
}

func TestCodeModeHookStopEndsTheScript(t *testing.T) {
	withHooks(t, `{"hooks":{"PreToolUse":[{"matcher":"probe","hooks":[`+hookCmd(`echo '{"continue":false,"stopReason":"halt here"}'`, "")+`]}]}}`)
	e, sp := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	_, err := e.runREPL(ctx, cs, "c1", `try { await tools.probe({n: 1}) } catch (e) {}
await tools.spywrite({})`, false, 0)
	if err == nil || !strings.Contains(err.Error(), "halt here") {
		t.Fatalf("err = %v", err)
	}
	if sp.probe.Load() != 0 || sp.write.Load() != 0 {
		t.Fatalf("calls ran after a hook stop: probe=%d write=%d", sp.probe.Load(), sp.write.Load())
	}
	if cs.fails != 0 {
		t.Fatalf("a hook stop counted as a failure")
	}
}

func TestCodeModeCancelAndTimeoutNotCounted(t *testing.T) {
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	cctx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	if _, err := e.runREPL(cctx, cs, "c1", `await tools.slow({})`, false, 0); err != nil {
		t.Fatal(err)
	}
	r, _ := e.runREPL(ctx, cs, "c2", `await tools.slow({})`, false, 50*time.Millisecond)
	if !r.IsError {
		t.Fatalf("a timed-out script succeeded: %s", r.Output)
	}
	if cs.fails != 0 {
		t.Fatalf("cancel/timeout counted: fails=%d (%s)", cs.fails, r.Output)
	}
}

func TestCodeModeBigValueKeepsTheResultReadable(t *testing.T) {
	e, _ := cmEngine(t, nil)
	ctx, cs := cmTurn(t, e, "s1", bypass())
	out, r := runCode(t, e, ctx, cs, `console.log("x".repeat(30000)); console.log("tail"); "y".repeat(1000000)`, false)
	if !out.OK || len(r.Output) > maxToolBytes || len(out.Notes) == 0 || !strings.Contains(out.Notes[0], "cut") {
		t.Fatalf("len=%d out.ok=%v notes=%v", len(r.Output), out.OK, out.Notes)
	}
}

func TestCodeModeFallbackEndToEnd(t *testing.T) {
	bad := reply{tool: ToolREPL, args: `{"code":"let x = ("}`}
	prov := &cmProvider{replies: []reply{
		bad, bad, bad,
		{tool: "read", args: `{"path":"note.txt"}`},
		{texts: []string{"turn one done"}},
		{texts: []string{"turn two done"}},
		{texts: []string{"turn three done"}},
	}}
	e, _ := cmEngine(t, prov)
	os.WriteFile(filepath.Join(e.root, "note.txt"), []byte("hello note"), 0o644)
	const sid = "20261124-000000-bbbbbbbb"
	turn := func(prompt string) []tn.StreamEvent {
		ch, err := e.Stream(context.Background(), sid, prompt, bypass())
		if err != nil {
			t.Fatal(err)
		}
		var evs []tn.StreamEvent
		for ev := range ch {
			evs = append(evs, ev)
		}
		return evs
	}
	var readOut string
	for _, ev := range turn("one") {
		if ev.Type == "tool_result" && ev.Name == "read" {
			readOut = ev.Output
		}
	}
	if !strings.Contains(readOut, "hello note") {
		t.Fatalf("direct read after the fallback = %q", readOut)
	}
	turn("two")
	if out, err := e.CodeModeCommand(sid, "on"); err != nil || !strings.HasPrefix(out, "code mode: on") {
		t.Fatalf("/codemode on: %q %v", out, err)
	}
	turn("three")
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.tools) != 7 {
		t.Fatalf("requests = %d: %v", len(prov.tools), prov.tools)
	}
	has := func(names []string, n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	for i := 0; i < 3; i++ {
		if strings.Join(prov.tools[i], ",") != "REPL,Poll" {
			t.Fatalf("request %d = %v", i, prov.tools[i])
		}
	}
	if !has(prov.tools[3], "read") || !has(prov.tools[3], "bash") {
		t.Fatalf("after the fallback, request 4 = %v", prov.tools[3])
	}
	if has(prov.tools[5], ToolREPL) || !has(prov.tools[5], "tool_search") {
		t.Fatalf("next turn is not on normal (tiered) tools: %v", prov.tools[5])
	}
	if strings.Join(prov.tools[6], ",") != "REPL,Poll" {
		t.Fatalf("after /codemode on: %v", prov.tools[6])
	}
}
