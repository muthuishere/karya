//go:build !tnbridge && !windows

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Freehand keeps the tools of an MCP server the user connected, next to
// bash and history, and they go through the same permission gate.
func TestFreehandKeepsMCPTools(t *testing.T) {
	mcpTool := func(c apiCall) string {
		for _, n := range toolNames(c) {
			if strings.Contains(n, "lookup_ticket") {
				return n
			}
		}
		return ""
	}
	var offered []string // the tools of the first request that had the MCP tool
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		tool := mcpTool(c)
		if tool == "" {
			return reply{text: "NO-MCP-TOOL-YET"}
		}
		if offered == nil {
			offered = toolNames(c)
		}
		_, at := userTurn(c)
		done := resultsSince(c, at)
		if len(done) == 0 {
			return reply{calls: []toolCall{{tool, map[string]any{"id": "T-42"}}}}
		}
		return reply{text: "the tracker said: " + done[0].text}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	calls := filepath.Join(t.TempDir(), "mcp-calls.log")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"tracker": map[string]any{
		"command": exe, "env": map[string]string{"KARYA_FAKE": "mcp", "KARYA_FAKE_MCP_LOG": calls}}}})
	writeFile(t, filepath.Join(dir, ".mcp.json"), string(cfg))
	e.vars = append(e.vars, "KARYA_TRUST_PROJECT_MCP=1") // a project server starts only once trusted

	// MCP servers connect beside startup; a new session picks the tools up.
	// Default mode first: the call must be asked about, and karya -p says no.
	var r result
	for i := 0; i < 40; i++ {
		r = e.runJSON(dir, "fake/m1", nil, "--harness", "freehand", "look up T-42")
		if !strings.Contains(r.Text, "NO-MCP-TOOL-YET") {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	mustOK(t, r)
	if offered == nil {
		t.Fatalf("freehand never offered the MCP tool: %q", r.Text)
	}
	slices.Sort(offered)
	want := []string{"bash", "history", "list_mcp_resources", "read_mcp_resource", mcpToolName(offered)}
	slices.Sort(want)
	if !slices.Equal(offered, want) {
		t.Fatalf("tools = %v, want %v", offered, want)
	}
	if !strings.Contains(r.Text, "Permission denied") {
		t.Fatalf("default mode did not ask before the MCP call: %q", r.Text)
	}
	if raw, _ := os.ReadFile(calls); len(raw) != 0 {
		t.Fatalf("the MCP server was called without approval: %s", raw)
	}

	// Bypass: the call runs and its answer reaches the model.
	r = e.runJSON(dir, "fake/m1", nil, "--bypass", "--harness", "freehand", "look up T-42")
	mustOK(t, r)
	if !strings.Contains(r.Text, "ticket T-42: the widget must be blue") {
		t.Fatalf("the MCP answer did not reach the model: %q", r.Text)
	}
	if raw, _ := os.ReadFile(calls); strings.TrimSpace(string(raw)) != "lookup_ticket T-42" {
		t.Fatalf("MCP server calls = %q", raw)
	}
	// The prompt tells the model where the extra tool comes from.
	if sys := api.all()[len(api.all())-1].systemText(); !strings.Contains(sys, "MCP server the user connected") {
		t.Fatalf("freehand prompt does not explain MCP tools: %q", sys)
	}
}

func mcpToolName(names []string) string {
	for _, n := range names {
		if strings.Contains(n, "lookup_ticket") {
			return n
		}
	}
	return ""
}
