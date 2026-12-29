package server

import (
	"context"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

func bashOf(t *testing.T) tn.Tool {
	t.Helper()
	e, _, _ := newEngine(t, Provider{BaseURL: "http://127.0.0.1:1", Style: tn.StyleOpenAI, Model: "m", KeyValue: "fake-key"})
	b, ok := e.tk.Load().Get("bash")
	if !ok {
		t.Fatal("no bash")
	}
	return b
}

// The model is told the limit and how to run longer work, before and after.
func TestBashTimeoutSaysHowToRunLonger(t *testing.T) {
	b := bashOf(t)
	schema := js(b.InputSchema)
	for _, want := range []string{"after 120s", "run_in_background", "bash_output"} {
		if !strings.Contains(b.Description, want) {
			t.Errorf("description lacks %q: %s", want, b.Description)
		}
	}
	if !strings.Contains(schema, "default 120000") {
		t.Errorf("schema names another default: %s", schema)
	}
	res, err := b.Execute(map[string]any{"command": "sleep 5", "timeout": float64(300)}, &tn.ToolContext{Ctx: context.Background()})
	if err != nil || !res.IsError {
		t.Fatalf("res = %+v, %v", res, err)
	}
	for _, want := range []string{"300ms", "stopped", "timeout", "milliseconds", "run_in_background", "bash_output"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("timeout error lacks %q: %s", want, res.Output)
		}
	}
}

func TestFreehandTimeoutSaysHowToRunLonger(t *testing.T) {
	f := oneCall(t, "bash", map[string]any{"command": "sleep 5", "timeout_s": 1})
	e, _, _ := newEngine(t, f.provider())
	if err := e.SetDefaultHarness(HarnessFreehand); err != nil {
		t.Fatal(err)
	}
	_, results := turnResults(t, e, "wait")
	if len(results) != 1 {
		t.Fatalf("results: %q", results)
	}
	for _, want := range []string{"killed after 1s timeout", "stopped", "timeout_s", "nohup"} {
		if !strings.Contains(results[0], want) {
			t.Errorf("lacks %q: %s", want, results[0])
		}
	}
}

// $ takes no options in a Code Mode script, so the script's own limit
// (timeout_ms, 10 minutes unless set) is what bounds its commands.
func TestCodeModeShellIsBoundedByTheScript(t *testing.T) {
	e, _ := cmEngine(t, nil)
	var args map[string]any
	h := bypass()
	h.OnChild = func(c ChildEvent) {
		if c.Tool == "bash" && c.Kind == "tool_call" {
			args = c.Args
		}
	}
	ctx, cs := cmTurn(t, e, "s1", h)
	runCode(t, e, ctx, cs, "await $`echo hi`", false)
	began := time.Now()
	if _, err := e.runREPL(ctx, cs, "call-y", "await $`sleep 30`", false, time.Second); err != nil || time.Since(began) > 10*time.Second {
		t.Errorf("timeout_ms did not stop the command: %v after %s", err, time.Since(began))
	}
	runCode(t, e, ctx, cs, "await $`echo hi`", false)
	if ms, _ := args["timeout"].(float64); ms < float64(cmRunTimeout.Milliseconds()) {
		t.Errorf("bash args = %v", args)
	}
}
