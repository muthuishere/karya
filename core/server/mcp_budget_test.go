package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
)

// fhEngine is an engine on the freehand harness against prov, with a HOME of
// its own. servers MCP tools of a fake server "big" are registered (and the
// server marked connected) when bigTools > 0; calls counts their calls.
func fhEngine(t *testing.T, prov *cmProvider, bigTools int, calls *atomic.Int32) *Toolnexus {
	return harnessEngine(t, HarnessFreehand, prov, bigTools, calls)
}

func harnessEngine(t *testing.T, harness string, prov *cmProvider, bigTools int, calls *atomic.Int32) *Toolnexus {
	t.Helper()
	t.Setenv("KARYA_WEB", "off")
	if os.Getenv("HOME") == realHome {
		home := t.TempDir()
		t.Setenv("HOME", home)
		pol := hooks.PolicyPath
		hooks.PolicyPath = func() string { return filepath.Join(home, "no-policy.json") }
		t.Cleanup(func() { hooks.PolicyPath = pol })
	}
	t.Setenv("KARYA_HARNESS", harness)
	t.Setenv("KARYA_CODE_MODE", "")
	t.Setenv("KARYA_TOOL_BUDGET", "")
	t.Setenv("KARYA_SETTINGS", "")
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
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
	if bigTools > 0 {
		// One server's worth of large schemas, as the 207-tool server that
		// made "what is 1 + 1" a 329k-token freehand request.
		long := strings.Repeat("A parameter the server documents at length. ", 30)
		for i := 0; i < bigTools; i++ {
			e.tk.Load().Register(tn.Tool{Name: fmt.Sprintf("big_tool_%03d", i), Description: "Big tool " + fmt.Sprint(i) + ". " + long, Source: tn.SourceMCP,
				Hints:       &tn.ToolHints{ReadOnly: true},
				InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string", "description": long}}},
				Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
					calls.Add(1)
					return tn.ToolResult{Output: "big ok"}, nil
				}})
		}
		e.mu.Lock()
		e.st["big"] = tn.StatusConnected
		e.mu.Unlock()
	}
	return e
}

func fhTurn(t *testing.T, e *Toolnexus, sid, prompt string) {
	t.Helper()
	ch, err := e.Stream(context.Background(), sid, prompt, bypass())
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
}

// With no MCP server freehand sends its own tools alone (freehandThreadTools):
// no tiers, no tool_search.
func TestFreehandWithoutMCPSendsBashAndHistory(t *testing.T) {
	prov := &cmProvider{}
	e := fhEngine(t, prov, 0, nil)
	fhTurn(t, e, "20261220-000000-fhplain", "what is 1 + 1")
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if got, want := strings.Join(prov.tools[0], ","), strings.Join(freehandThreadTools, ","); got != want {
		t.Fatalf("freehand tools = %s", got)
	}
}

// A large MCP server does not push the standard loop's core tools out of
// the request: its tools are listed while the budget holds, then named.
func TestStandardKeepsCoreToolsWithManyMCPTools(t *testing.T) {
	var sizes []int
	prov := &cmProvider{onBody: func(body map[string]any) {
		b, _ := json.Marshal(body["tools"])
		sizes = append(sizes, len(b))
	}}
	var calls atomic.Int32
	e := harnessEngine(t, HarnessStandard, prov, 200, &calls)
	fhTurn(t, e, "20261220-000000-stdbudget", "what is 1 + 1")
	prov.mu.Lock()
	defer prov.mu.Unlock()
	names := "," + strings.Join(prov.tools[0], ",") + ","
	for _, want := range []string{"bash", "read", "edit", "tool_search", "call_tool"} {
		if !strings.Contains(names, ","+want+",") {
			t.Fatalf("standard request tools %v lack %s", prov.tools[0], want)
		}
	}
	if sizes[0] > 60_000 {
		t.Fatalf("standard tools = %d bytes", sizes[0])
	}
}

// registerBig adds n large MCP tools of a server "big" to a running engine,
// as a server that connects after the session's first turn.
func registerBig(e *Toolnexus, n int) {
	long := strings.Repeat("A parameter the server documents at length. ", 30)
	for i := 0; i < n; i++ {
		e.tk.Load().Register(tn.Tool{Name: fmt.Sprintf("big_tool_%03d", i), Description: "Big tool. " + long, Source: tn.SourceMCP,
			InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string", "description": long}}},
			Execute:     func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) { return tn.ToolResult{Output: "ok"}, nil }})
	}
	e.mu.Lock()
	e.st["big"] = tn.StatusConnected
	e.mu.Unlock()
}

// A server that connects after a session's first turn does not push the
// standard loop's core tools out: its tools are deferred.
func TestLateMCPServerStaysInBudget(t *testing.T) {
	for _, h := range []string{HarnessStandard} { // freehand reaches MCP from bash (tn-tool), not through tiers
		t.Run(h, func(t *testing.T) {
			var sizes []int
			prov := &cmProvider{onBody: func(body map[string]any) {
				b, _ := json.Marshal(body["tools"])
				sizes = append(sizes, len(b))
			}}
			e := harnessEngine(t, h, prov, 0, nil)
			const sid = "20261220-000000-latemcp"
			fhTurn(t, e, sid, "one")
			registerBig(e, 200)
			fhTurn(t, e, sid, "two")
			fhTurn(t, e, sid, "three")
			prov.mu.Lock()
			defer prov.mu.Unlock()
			if len(sizes) != 3 {
				t.Fatalf("requests = %d", len(sizes))
			}
			if sizes[1] > 60_000 || sizes[2] != sizes[1] {
				t.Fatalf("tools bytes per turn = %v (want turn 2 under 60 KB and turn 3 the same)", sizes)
			}
			names := "," + strings.Join(prov.tools[1], ",") + ","
			for _, want := range []string{"bash", "tool_search", "call_tool"} {
				if !strings.Contains(names, ","+want+",") {
					t.Fatalf("turn 2 tools %v lack %s", prov.tools[1], want)
				}
			}
		})
	}
}
