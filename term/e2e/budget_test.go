//go:build !windows

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Prompt-size budgets: what the first request for "what is 1 + 1" weighs,
// per harness. The budgets come from what each harness is documented to send
// (docs/usage.md "Harnesses"):
//   - standard: core tools in full, the rest named in tool_search's list,
//     a system prompt of a few KB (TestStandardBaselineStaysSmall holds
//     tools+system to 14,000 bytes). Whole request: 20 KB.
//   - freehand: two tools (bash, history) and "one short paragraph" plus
//     rules and pointers. Whole request: 4 KB.
//   - codemode: REPL and Poll, with the op list in the prompt. Whole
//     request: 16 KB.
// A connected MCP server must not change that much: standard defers MCP
// tools behind tool_search, and so must every harness. With 200 MCP tools
// (~300 KB of schemas) each harness gets 32 KB of headroom on top.

var emptyBudget = map[string]int{"standard": 20_000, "freehand": 4_000, "codemode": 16_000}

const mcpHeadroom = 32_000

// knownBloat names harnesses whose MCP budget fails on main for a bug that
// is being fixed. Drop the entry when the fix lands (branch fix-context-bloat:
// freehand keeps every MCP tool schema in full, core/server/harness.go
// freehandHarness.Tools, and the engine sets tiers=nil for freehand).
var knownBloat = map[string]string{"freehand": "fix-context-bloat"}

// requestBreakdown is where a request's bytes go.
func requestBreakdown(c apiCall) string {
	msgs := 0
	for _, m := range c.Messages {
		b, _ := json.Marshal(m)
		msgs += len(b)
	}
	return fmt.Sprintf("total %d bytes = system %d + tools %d (%d tools) + messages %d (+ envelope)",
		len(c.Raw), len(c.System), len(c.Tools), len(toolNames(c)), msgs)
}

func TestPromptBudgetEmptyFolder(t *testing.T) {
	for _, h := range harnesses {
		t.Run(h, func(t *testing.T) {
			api := newFakeAPI(t, "openai", harnessModel(h))
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			r := e.runJSON(folder(t), "fake/m1", nil, "--harness", h, "what is 1 + 1")
			mustOK(t, r)
			for i, c := range api.all() {
				t.Logf("request %d: %s", i, requestBreakdown(c))
				if len(c.Raw) > emptyBudget[h] {
					t.Errorf("%s request %d is %d bytes, budget %d: %s", h, i, len(c.Raw), emptyBudget[h], requestBreakdown(c))
				}
			}
		})
	}
}

// mcpToolCount and mcpSchemaPad make fakeMCPMany's tools/list about 300 KB,
// like a real server with a couple of hundred tools.
const mcpToolCount, mcpSchemaPad = 200, 1500

// fakeMCPMany is a stdio MCP server with mcpToolCount tools, each with a
// large input schema. Calls answer "called <name>".
func fakeMCPMany() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 8<<20)
	pad := strings.Repeat("Optional; validated server side. ", mcpSchemaPad/33+1)[:mcpSchemaPad]
	var tools []any
	for i := 0; i < mcpToolCount; i++ {
		tools = append(tools, map[string]any{"name": fmt.Sprintf("bulk_tool_%03d", i), "description": "Bulk tool number " + fmt.Sprint(i) + ".",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"query": map[string]any{"type": "string", "description": pad}}}})
	}
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || m.ID == nil {
			continue
		}
		var result any = map[string]any{}
		switch m.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "bulk", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": tools}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "called " + m.Params.Name}}}
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
		fmt.Println(string(out))
	}
}

// withBulkMCP writes a .mcp.json naming fakeMCPMany into dir.
func withBulkMCP(t *testing.T, dir string) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"bulk": map[string]any{
		"command": exe, "env": map[string]string{"KARYA_FAKE": "mcpmany"}}}})
	writeFile(t, filepath.Join(dir, ".mcp.json"), string(cfg))
}

// waitMCPConnected polls the folder server's log until the bulk server has
// connected. Turns do not wait for MCP servers, so a turn sent earlier would
// measure a request without them.
func waitMCPConnected(t *testing.T, dir string) {
	t.Helper()
	logf := filepath.Join(dir, ".karya", "karyad.log")
	deadline := time.Now().Add(30 * time.Second)
	for {
		b, _ := os.ReadFile(logf)
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "bulk") && strings.Contains(line, "connected") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the bulk MCP server never connected; karyad.log:\n%.3000s", b)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestPromptBudgetWithManyMCPTools: the first "what is 1 + 1" request in a
// folder with a 200-tool MCP server connected. Live, the freehand harness sent
// 328,941 tokens for this; standard defers the tools.
func TestPromptBudgetWithManyMCPTools(t *testing.T) {
	for _, h := range harnesses {
		t.Run(h, func(t *testing.T) {
			api := newFakeAPI(t, "openai", harnessModel(h))
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			e.vars = append(e.vars, "KARYA_TRUST_PROJECT_MCP=1") // project MCP servers start only when trusted (branch project-mcp-trust)
			dir := folder(t)
			withBulkMCP(t, dir)
			mustOK(t, e.runJSON(dir, "fake/m1", nil, "--harness", h, "warm up: start the server")) // starts the server and its MCP clients
			waitMCPConnected(t, dir)
			n := len(api.all())
			r := e.runJSON(dir, "fake/m1", nil, "--harness", h, "what is 1 + 1")
			mustOK(t, r)
			calls := api.all()[n:]
			if len(calls) == 0 {
				t.Fatal("no request recorded")
			}
			c := calls[0]
			t.Logf("%s with %d MCP tools: %s; tools %v", h, mcpToolCount, requestBreakdown(c), toolNames(c))
			if h == "standard" { // a small request is no good if it lost the core tools
				for _, core := range []string{"bash", "read", "edit"} {
					if !slices.Contains(toolNames(c), core) {
						knownBug(t, "standard-mcp-drops-core-tools", "with %d MCP tools connected the standard request no longer offers %s (fixed on fix-context-bloat d7be8f2); tools %v", mcpToolCount, core, toolNames(c))
					}
				}
			}
			budget := emptyBudget[h] + mcpHeadroom
			if len(c.Raw) <= budget {
				return
			}
			if fix, ok := knownBloat[h]; ok {
				knownBug(t, fix, "%s first request is %d bytes with %d MCP tools connected, budget %d: %s", h, len(c.Raw), mcpToolCount, budget, requestBreakdown(c))
				return
			}
			t.Errorf("%s first request is %d bytes with %d MCP tools connected, budget %d: %s", h, len(c.Raw), mcpToolCount, budget, requestBreakdown(c))
		})
	}
}
