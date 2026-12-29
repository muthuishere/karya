package server

import (
	"context"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// turnResults runs one turn in the asking mode, approving every ask, and
// returns what was asked and what each tool call answered.
func turnResults(t *testing.T, e *Toolnexus, prompt string) (asks, results []string) {
	t.Helper()
	ch, err := e.Stream(context.Background(), "s1", prompt, TurnHooks{WaitFor: func(r tn.Request) (tn.Answer, error) {
		asks = append(asks, r.Prompt)
		return tn.Answer{ID: r.ID, Ok: true}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		switch ev.Type {
		case "error":
			t.Fatalf("turn error: %v", ev.Err)
		case "tool_result":
			results = append(results, ev.Output)
		}
	}
	return asks, results
}

// oneCall is a provider whose first reply calls tool with args.
func oneCall(t *testing.T, tool string, args map[string]any) *scriptedLLM {
	return newScriptedLLM(t, tn.StyleAnthropic, func(_ llmCall, n int) llmReply {
		if n == 1 {
			return llmReply{tool: tool, args: args}
		}
		return llmReply{text: "done"}
	})
}

// A model that knows call_tool sometimes wraps a direct call the same way:
// bash {"arguments": "{\"command\": \"ls\"}"}. The wrapper is taken off
// before the ask, so what is approved is what runs.
func TestWrappedArgumentsAreUnwrappedBeforeTheAsk(t *testing.T) {
	for _, harness := range []string{HarnessStandard, HarnessFreehand} {
		for name, args := range map[string]map[string]any{
			"json string":   {"arguments": `{"command":"echo wrapped-$((40+2))"}`},
			"object":        {"arguments": map[string]any{"command": "echo wrapped-$((40+2))"}},
			"with the name": {"name": "bash", "arguments": map[string]any{"command": "echo wrapped-$((40+2))"}},
		} {
			t.Run(harness+"/"+name, func(t *testing.T) {
				f := oneCall(t, "bash", args)
				e, _, _ := newEngine(t, f.provider())
				if err := e.SetDefaultHarness(harness); err != nil {
					t.Fatal(err)
				}
				asks, results := turnResults(t, e, "list it")
				if len(asks) != 1 || !strings.Contains(asks[0], "echo wrapped-") || strings.Contains(asks[0], "arguments") {
					t.Errorf("asked: %q", asks)
				}
				if len(results) != 1 || !strings.Contains(results[0], "wrapped-42") {
					t.Errorf("results: %q", results)
				}
			})
		}
	}
}

// What is not plainly a wrapped call is not guessed at: nothing is asked or
// run, and the model is told how to call the tool.
func TestAmbiguousWrappedArgumentsAreRefused(t *testing.T) {
	for _, harness := range []string{HarnessStandard, HarnessFreehand} {
		for name, args := range map[string]map[string]any{
			"raw string":     {"arguments": "echo never-run"},
			"unknown key":    {"arguments": map[string]any{"command": "echo never-run", "cwd": "x"}},
			"no command":     {"arguments": map[string]any{}},
			"another's name": {"name": "write", "arguments": map[string]any{"command": "echo never-run"}},
		} {
			t.Run(harness+"/"+name, func(t *testing.T) {
				f := oneCall(t, "bash", args)
				e, _, _ := newEngine(t, f.provider())
				if err := e.SetDefaultHarness(harness); err != nil {
					t.Fatal(err)
				}
				asks, results := turnResults(t, e, "list it")
				if len(asks) != 0 {
					t.Errorf("asked: %q", asks)
				}
				if len(results) != 1 || !strings.Contains(results[0], `{"command": ...}`) {
					t.Errorf("results: %q", results)
				}
			})
		}
	}
}

// freehand's bash formats a missing command as "<nil>" and would run it.
func TestFreehandBashWithoutACommandRunsNothing(t *testing.T) {
	f := oneCall(t, "bash", map[string]any{"cmd": "echo never-run"})
	e, _, _ := newEngine(t, f.provider())
	if err := e.SetDefaultHarness(HarnessFreehand); err != nil {
		t.Fatal(err)
	}
	if _, results := turnResults(t, e, "list it"); len(results) != 1 || results[0] != "bash: command is required" {
		t.Errorf("results: %q", results)
	}
}

// A tool whose own arguments are called "arguments" keeps them.
func TestToolWithItsOwnArgumentsFieldIsLeftAlone(t *testing.T) {
	var got map[string]any
	f := oneCall(t, "srv_call_tool", map[string]any{"name": "x", "arguments": map[string]any{"q": "1"}})
	e, _, _ := newEngine(t, f.provider())
	e.tk.Load().Register(tn.Tool{Name: "srv_call_tool", Source: tn.SourceCustom, Description: "d", Hints: &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "arguments": map[string]any{"type": "object"}}},
		Execute: func(a map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			got = a
			return tn.ToolResult{Output: "ok"}, nil
		}})
	turnResults(t, e, "go")
	if got["name"] != "x" || got["arguments"] == nil {
		t.Errorf("args = %v", got)
	}
}

// Toolnexus drops a reply whose tool arguments are not a JSON object and asks
// again with a fixed message. A reply cut off at the output limit looks the
// same, and the message must say so, or the model writes the same long call.
func TestCorrectiveMessageNamesTheOutputLimit(t *testing.T) {
	f := newScriptedLLM(t, tn.StyleAnthropic, func(_ llmCall, n int) llmReply {
		if n == 1 {
			return llmReply{tool: "bash", raw: `{"command":"cat > big <<EOF`, cut: true}
		}
		return llmReply{text: "done"}
	})
	e, _, _ := newEngine(t, f.provider())
	turnResults(t, e, "write a big file")
	calls := f.got()
	if len(calls) != 2 {
		t.Fatalf("requests = %d", len(calls))
	}
	msgs, _ := calls[1].body["messages"].([]any)
	// The cut reply is dropped, so the message follows the user's own.
	for _, m := range msgs {
		if m.(map[string]any)["role"] == "assistant" {
			t.Errorf("the dropped reply was sent back: %s", js(m))
		}
	}
	last := js(msgs[len(msgs)-1])
	if !strings.Contains(last, "could not be used") || !strings.Contains(last, "output limit") {
		t.Errorf("corrective message = %s", last)
	}
}

// A tool that takes a "name" itself, called with a stray "arguments" (as the
// skill tool often is), is not a wrapped call.
func TestToolWithItsOwnNameIsNotAWrappedCall(t *testing.T) {
	skill := tn.Tool{Name: "skill", InputSchema: tn.JSONSchema{"type": "object", "required": []string{"name"},
		"properties": map[string]any{"name": map[string]any{"type": "string"}}}}
	if inner, refuse := unwrapArguments(skill, map[string]any{"name": "commit", "arguments": "fix the typo"}); inner != nil || refuse != nil {
		t.Fatalf("inner=%v refuse=%+v", inner, refuse)
	}
}
