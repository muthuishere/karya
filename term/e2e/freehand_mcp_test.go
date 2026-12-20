//go:build !windows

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

// Freehand bridges connected MCP server tools through tn-tool instead of
// offering them as direct model tools, keeping the model's surface to bash
// alone while still gating calls through Karya's permission hooks.
func TestFreehandKeepsMCPTools(t *testing.T) {
	findTicketTool := func(listOut string) string {
		for _, line := range strings.Split(listOut, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && strings.Contains(fields[0], "lookup_ticket") {
				return fields[0]
			}
		}
		return ""
	}
	var offered []string
	var ticketTool string
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		if offered == nil {
			offered = toolNames(c)
		}
		prompt, at := userTurn(c)
		done := resultsSince(c, at)
		if strings.Contains(prompt, "denied check") {
			if len(done) == 0 {
				return bash(`tn-tool call ` + ticketTool + ` '{"id":"T-99"}'`)
			}
			return reply{text: "denied check: " + done[0].text}
		}
		switch len(done) {
		case 0:
			return bash("tn-tool list")
		case 1:
			name := findTicketTool(done[0].text)
			if name == "" {
				return reply{text: "NO-MCP-TOOL-YET"}
			}
			ticketTool = name
			return bash(`tn-tool call ` + name + ` '{"id":"T-42"}'`)
		}
		return reply{text: "the tracker said: " + done[len(done)-1].text}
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

	// MCP servers connect beside startup; poll until tn-tool list sees it.
	var r result
	for i := 0; i < 40; i++ {
		r = e.runJSON(dir, "fake/m1", nil, "--bypass", "--harness", "freehand", "look up T-42")
		if !strings.Contains(r.Text, "NO-MCP-TOOL-YET") {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	mustOK(t, r)
	if ticketTool == "" {
		t.Fatalf("freehand never bridged the MCP tool via tn-tool: %q", r.Text)
	}
	if !slices.Equal(offered, []string{"bash"}) {
		t.Fatalf("offered model tools = %v, want [bash] (MCP tools should be bridged via tn-tool)", offered)
	}
	if !strings.Contains(r.Text, "ticket T-42: the widget must be blue") {
		t.Fatalf("the MCP answer did not reach the model: %q", r.Text)
	}
	if raw, _ := os.ReadFile(calls); strings.TrimSpace(string(raw)) != "lookup_ticket T-42" {
		t.Fatalf("MCP server calls = %q, want lookup_ticket T-42", raw)
	}

	// Default mode (no --bypass): attempting to call via bash/tn-tool is denied.
	r2 := e.runJSON(dir, "fake/m1", nil, "--harness", "freehand", "denied check")
	mustOK(t, r2)
	if !strings.Contains(r2.Text, "Permission denied") {
		t.Fatalf("default mode did not refuse the call: %q", r2.Text)
	}
	if raw, _ := os.ReadFile(calls); strings.TrimSpace(string(raw)) != "lookup_ticket T-42" {
		t.Fatalf("the MCP server was called without approval: %s", raw)
	}

	// The prompt explains tn-tool for bridged tools.
	if sys := api.all()[len(api.all())-1].systemText(); !strings.Contains(sys, "tn-tool") {
		t.Fatalf("freehand prompt does not explain tn-tool: %q", sys)
	}
}
