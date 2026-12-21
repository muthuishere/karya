package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// childCalls runs one turn whose main agent delegates to a sub-agent of type
// agent, and returns the sub-agent's model calls and the tool result the main
// agent got. child answers the sub-agent's n-th call (from 1).
func childCalls(t *testing.T, style tn.ClientStyle, agent, agentFile string, child func(c llmCall, n int) llmReply) ([]llmCall, string) {
	t.Helper()
	home := isolate(t)
	const soul = "You are the sub-agent under test."
	var calls []llmCall
	var result string
	f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
		if strings.Contains(c.system, soul) || strings.HasPrefix(c.system, subagentSoul) {
			calls = append(calls, c)
			return child(c, len(calls))
		}
		if strings.Contains(c.messages(), "duration_ms") { // the task call's result is in
			result = newestToolResult(c)
			return llmReply{text: "main is done", in: 20, out: 5}
		}
		return llmReply{tool: "task", args: map[string]any{"prompt": "look into it", "agent": agent}, in: 20, out: 5}
	})
	if agentFile != "" {
		dir := filepath.Join(home, ".karya", "agents")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, agent+".md"), []byte("---\ndescription: a test agent\n"+agentFile+"---\n"+soul+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e, _, _ := newEngine(t, f.provider())
	runTurn(t, e, "s1", "please delegate")
	if result == "" {
		t.Fatal("the main agent never got a result from the sub-agent")
	}
	return calls, result
}

// newestToolResult is the newest tool result in c, in either dialect.
func newestToolResult(c llmCall) string {
	msgs, _ := c.body["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if m["role"] == "tool" {
			return fmt.Sprint(m["content"])
		}
		blocks, _ := m["content"].([]any)
		for _, x := range blocks {
			if b, _ := x.(map[string]any); b["type"] == "tool_result" {
				return fmt.Sprint(b["content"])
			}
		}
	}
	return ""
}

func globReply(n int) llmReply {
	return llmReply{tool: "glob", args: map[string]any{"pattern": fmt.Sprintf("*.none%d", n)}, in: 50, out: 5}
}

// A sub-agent may need more than the toolnexus default of 6 model calls.
func TestSubagentWorksPastSixRounds(t *testing.T) {
	for _, style := range bothStyles {
		t.Run(string(style), func(t *testing.T) {
			calls, res := childCalls(t, style, "general", "", func(_ llmCall, n int) llmReply {
				if n <= 9 {
					return globReply(n)
				}
				return llmReply{text: "REPORT: it is in main.go:12", in: 50, out: 5}
			})
			if !strings.Contains(res, "REPORT: it is in main.go:12") {
				t.Errorf("the main agent got %q", res)
			}
			if len(calls) != 10 {
				t.Errorf("%d sub-agent calls, want 10", len(calls))
			}
			if strings.Contains(res, "limit") {
				t.Errorf("a sub-agent that finished is said to have hit a limit: %q", res)
			}
		})
	}
}

// At its limit a sub-agent is asked for a report of what it has, and its
// tools are refused from then on. The limit is set in the agent's file.
func TestSubagentReportsAtItsLimit(t *testing.T) {
	for _, style := range bothStyles {
		for name, stopsAfter := range map[string]int{"reports when asked": 1, "tries one more tool": 2} {
			t.Run(string(style)+"/"+name, func(t *testing.T) {
				asked := 0
				calls, res := childCalls(t, style, "short", "max_turns: 3\n", func(c llmCall, n int) llmReply {
					if strings.Contains(c.messages(), "final report now") {
						if asked++; asked >= stopsAfter {
							return llmReply{text: "REPORT: half of it is in main.go:12", in: 50, out: 5}
						}
					}
					return globReply(n)
				})
				if want := 3 + stopsAfter; len(calls) != want {
					t.Errorf("%d sub-agent calls, want %d (3 of work, then the report)", len(calls), want)
				}
				if !strings.Contains(res, "REPORT: half of it is in main.go:12") {
					t.Errorf("the report did not reach the main agent: %q", res)
				}
				if !strings.Contains(res, "limit of 3") {
					t.Errorf("the main agent is not told that the work was cut short: %q", res)
				}
				if stopsAfter == 2 && !strings.Contains(newestToolResult(calls[len(calls)-1]), "not run") {
					t.Errorf("a tool ran after the limit: %q", newestToolResult(calls[len(calls)-1]))
				}
			})
		}
	}
}

// A model that goes on calling tools gets no report out; what it said along
// the way still reaches the main agent.
func TestSubagentThatNeverReportsReturnsItsNotes(t *testing.T) {
	for _, style := range bothStyles {
		t.Run(string(style), func(t *testing.T) {
			calls, res := childCalls(t, style, "short", "maxTurns: 2\n", func(_ llmCall, n int) llmReply {
				rp := globReply(n)
				rp.text = fmt.Sprintf("note %d: looked at file%d.go", n, n)
				return rp
			})
			if len(calls) != 4 {
				t.Errorf("%d sub-agent calls, want 4 (2 of work, 2 asked for the report)", len(calls))
			}
			for _, want := range []string{"note 1: looked at file1.go", "note 4: looked at file4.go", "without a final report"} {
				if !strings.Contains(res, want) {
					t.Errorf("result lacks %q: %q", want, res)
				}
			}
			if strings.Contains(res, "hit maxTurns") {
				t.Errorf("the bare toolnexus message is all that came back: %q", res)
			}
		})
	}
}

// A sub-agent keeps its whole context, so more rounds can fill the window.
// It is asked for its report before the provider refuses the request.
func TestSubagentReportsWhenItsContextIsNearlyFull(t *testing.T) {
	run := &childRun{limit: 50, full: 1000}
	o := run.limitHooks(&tn.Hooks{})
	small := []any{map[string]any{"role": "user", "content": "task"}}
	if ov, err := o.BeforeLLM(context.Background(), tn.BeforeLLMEvent{Messages: small, Turn: 0}); ov != nil || err != nil {
		t.Fatalf("asked for a report at once: %v %v", ov, err)
	}
	big := append(small, map[string]any{"role": "user", "content": strings.Repeat("words ", 2000)})
	ov, err := o.BeforeLLM(context.Background(), tn.BeforeLLMEvent{Messages: big, Turn: 1})
	if err != nil || ov == nil || !strings.Contains(js(ov.Messages[len(ov.Messages)-1]), "final report now") {
		t.Fatalf("not asked for a report on a full context: %v %v", ov, err)
	}
	if len(big) != 2 {
		t.Fatal("the hook changed the caller's messages")
	}
	if r, _ := o.BeforeTool(context.Background(), tn.BeforeToolEvent{Name: "glob"}); r == nil || r.Result == nil || !r.Result.IsError {
		t.Fatalf("a tool ran on a full context: %v", r)
	}
	if _, err := o.BeforeLLM(context.Background(), tn.BeforeLLMEvent{Messages: big, Turn: 2}); err != nil {
		t.Fatalf("no second chance to report: %v", err)
	}
	if _, err := o.BeforeLLM(context.Background(), tn.BeforeLLMEvent{Messages: big, Turn: 3}); err == nil {
		t.Fatal("a sub-agent that does not report goes on calling the model")
	}
	if got := run.finish(tn.ToolResult{IsError: true, Output: "x"}); !strings.Contains(got.Output, "context") {
		t.Fatalf("the main agent is not told why: %q", got.Output)
	}
}

func TestSubagentMaxTurnsSetting(t *testing.T) {
	dir := t.TempDir()
	for name, line := range map[string]string{"a": "max_turns: 12", "b": "maxTurns: 7", "c": "", "d": "max_turns: many", "e": "max_turns: -3"} {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte("---\ndescription: d\n"+line+"\n---\nsoul\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]int{}
	for _, ty := range subagentTypes(nil, []string{dir}) {
		got[ty.Name] = ty.MaxTurns
	}
	for name, want := range map[string]int{"a": 12, "b": 7, "c": 0, "d": 0, "e": 0} {
		if got[name] != want {
			t.Errorf("%s: max turns %d, want %d", name, got[name], want)
		}
	}
	e := &Toolnexus{maxTurns: 50}
	for _, tc := range []struct {
		env  string
		ty   subagentType
		want int
	}{
		{"", subagentType{}, 25},             // fewer than the main agent's
		{"20", subagentType{}, 20},           // the user's own default
		{"20", subagentType{MaxTurns: 7}, 7}, // the type's own wins
		{"40", subagentType{}, 40},           // which may be more
		{"soon", subagentType{}, 25},         // not a number
		{"", subagentType{MaxTurns: 80}, 80}, // may be more than the main agent's
	} {
		t.Setenv("KARYA_SUBAGENT_MAX_TURNS", tc.env)
		if n := e.childMaxTurns(tc.ty); n != tc.want {
			t.Errorf("KARYA_SUBAGENT_MAX_TURNS=%q, type %d: limit %d, want %d", tc.env, tc.ty.MaxTurns, n, tc.want)
		}
	}
	t.Setenv("KARYA_SUBAGENT_MAX_TURNS", "")
	if n := (&Toolnexus{maxTurns: 10}).childMaxTurns(subagentType{}); n != 10 {
		t.Errorf("limit %d under a main agent's of 10", n)
	}
}
