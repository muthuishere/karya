//go:build tnbridge

package server

import (
	"context"
	"slices"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/harness/freehand"
)

// freehandThreadTools is what a freehand thread is offered: bash; the
// other tools are reached from bash through tn-tool.
var freehandThreadTools = []string{"bash"}

// TestFreehandToolSurface: what a freehand run offers the model, whatever
// else the session's toolkit holds.
func TestFreehandToolSurface(t *testing.T) {
	tool := func(name string, src tn.ToolSource) tn.Tool {
		return tn.Tool{Name: name, Source: src, Description: name, InputSchema: tn.JSONSchema{"type": "object"},
			Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) { return tn.ToolResult{}, nil }}
	}
	host := []tn.Tool{
		tool("bash", tn.SourceBuiltin), tool("read", tn.SourceBuiltin), tool("edit", tn.SourceBuiltin), tool("grep", tn.SourceBuiltin), tool("glob", tn.SourceBuiltin),
		tool("task", tn.SourceCustom), tool("thread_spawn", tn.SourceCustom), tool("memory_write", tn.SourceCustom), tool("skill", tn.SourceSkill),
		tool("write_plan", tn.SourceCustom), tool("exit_plan_mode", tn.SourceCustom),
		tool("list_mcp_resources", tn.SourceMCP), tool("read_mcp_resource", tn.SourceMCP),
	}
	cases := []struct {
		name  string
		extra []tn.Tool
		plan  bool
		want  []string
	}{
		{name: "plain", want: []string{"bash"}},
		{name: "a connected MCP server", extra: []tn.Tool{tool("github_search", tn.SourceMCP)},
			want: []string{"bash"}},
		{name: "plan mode", plan: true, want: []string{"bash", "exit_plan_mode", "glob", "grep", "read", "write_plan"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false})
			if err != nil {
				t.Fatal(err)
			}
			tk.Register(append(append([]tn.Tool{}, host...), c.extra...)...)
			h, err := buildHarness(HarnessFreehand, t.TempDir(), harnessOpts{
				planMode:      func() bool { return c.plan },
				prompt:        "the session prompt",
				replacePrompt: true,
				hooks:         &tn.Hooks{},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			var got []string
			for _, tl := range h.Tools(tk).Tools() {
				got = append(got, tl.Name)
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Fatalf("offered %v, want %v", got, c.want)
			}
			if len(tk.Tools()) != len(host)+len(c.extra) {
				t.Fatal("the session's own toolkit was changed")
			}
			if p := h.Prompt("ignored base"); p != "the session prompt" {
				t.Fatalf("a session's composed prompt was changed: %q", p)
			}
		})
	}
	// A thread keeps its persona and gains the freehand text.
	h, err := buildHarness(HarnessFreehand, t.TempDir(), harnessOpts{hooks: &tn.Hooks{}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if p := h.Prompt("You review code."); !strings.HasPrefix(p, "You review code.") ||
		!strings.Contains(p, "through bash") || !strings.Contains(p, "{transcript_path}") || !strings.Contains(p, "tn-tool") {
		t.Fatalf("thread prompt = %q", p)
	}
}

func TestIsFreehandBashError(t *testing.T) {
	cases := []struct {
		out  string
		want bool
	}{
		{"hello\n[exit 0, 0.1s]", false},
		{"[exit 0, 0.0s]", false},
		{"oops\n[exit 1, 0.2s]", true},
		{"[exit 127, 0.0s]", true},
		{"[exit -1, 0.0s]", true},
		{"partial\n[killed after 5s timeout]", true},
		{"[killed after 120s timeout]", true},
		{"output mentioning [exit 1, 0.1s]\n[exit 0, 0.2s]", false},
		{"plain output", false},
	}
	for _, c := range cases {
		if got := isFreehandBashError(c.out); got != c.want {
			t.Errorf("isFreehandBashError(%q) = %v, want %v", c.out, got, c.want)
		}
	}
}

func TestFreehandCostFunc(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	reloadPrices()

	cost := freehandCostFunc("anthropic", "claude-sonnet-4-20250514")
	usd, ok := cost(freehand.MeterUsage{Model: "claude-sonnet-4-20250514", PromptTokens: 1_000_000, CompletionTokens: 100_000})
	if !ok || usd <= 0 {
		t.Fatalf("known model cost = (%v, %v), want (>0, true)", usd, ok)
	}

	unknown := freehandCostFunc("custom", "no-such-model-xyz")
	if usd, ok := unknown(freehand.MeterUsage{Model: "no-such-model-xyz", PromptTokens: 1000}); ok || usd != 0 {
		t.Fatalf("unknown model cost = (%v, %v), want (0, false)", usd, ok)
	}

	na := freehandCostFunc("ollama", "llama3")
	if usd, ok := na(freehand.MeterUsage{Model: "llama3", PromptTokens: 1000}); ok || usd != 0 {
		t.Fatalf("NA model cost = (%v, %v), want (0, false)", usd, ok)
	}
}
