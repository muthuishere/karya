//go:build !tnbridge

package server

import (
	"context"
	"slices"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// freehandThreadTools is what a freehand thread is offered.
var freehandThreadTools = []string{"bash", "history"}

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
		{name: "plain", want: []string{"bash", "history"}},
		{name: "a connected MCP server", extra: []tn.Tool{tool("github_search", tn.SourceMCP)},
			want: []string{"bash", "github_search", "history", "list_mcp_resources", "read_mcp_resource"}},
		{name: "plan mode", plan: true, want: []string{"bash", "exit_plan_mode", "glob", "grep", "history", "read", "write_plan"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false})
			if err != nil {
				t.Fatal(err)
			}
			tk.Register(append(append([]tn.Tool{}, host...), c.extra...)...)
			h, err := buildHarness(HarnessFreehand, t.TempDir(), harnessOpts{planMode: func() bool { return c.plan }, replacePrompt: true})
			if err != nil {
				t.Fatal(err)
			}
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
			if p := h.Prompt("the session prompt"); p != "the session prompt" {
				t.Fatalf("a session's composed prompt was changed: %q", p)
			}
		})
	}
	// A thread keeps its persona and gains the freehand text.
	h, _ := buildHarness(HarnessFreehand, t.TempDir(), harnessOpts{})
	if p := h.Prompt("You review code."); !strings.HasPrefix(p, "You review code.") || !strings.Contains(p, "through bash") {
		t.Fatalf("thread prompt = %q", p)
	}
}
