package ui

import (
	"testing"

	"github.com/muthuishere/karya/term/internal/wire"
)

func sentQuery(sent []wire.Out, name, arg string) bool {
	for _, o := range sent {
		if q, ok := o.(wire.Query); ok && q.Name == name && q.Arg == arg {
			return true
		}
	}
	return false
}

// Project MCP servers held back until trusted: the server's note reaches the
// transcript and ctl status; /mcp list and /mcp trust go to the server; a
// trust refreshes the note.
func TestUntrustedProjectMCP(t *testing.T) {
	var sent []wire.Out
	m := New(Config{Send: func(o wire.Out) { sent = append(sent, o) }})
	note := "skipped 1 untrusted project MCP server(s): evil (.mcp.json). Review them (/mcp list), then run /mcp trust"
	m.Update(InMsg{wire.Result{Query: "mcp_untrusted", Output: note}})
	if got := m.CtlState().MCPUntrusted; got != note {
		t.Fatalf("ctl status mcp_untrusted = %q", got)
	}
	m.Update(InMsg{wire.Result{Query: "mcp_untrusted", Output: "unknown query", Error: true}}) // an older server
	if got := m.CtlState().MCPUntrusted; got != note {
		t.Fatalf("an error replaced the note: %q", got)
	}

	for _, arg := range []string{"list", "trust"} {
		sent = nil
		if ok, _ := m.runSlash("/mcp " + arg); !ok || !sentQuery(sent, "mcp", arg) {
			t.Fatalf("/mcp %s sent %+v", arg, sent)
		}
	}
	sent = nil
	if ok, _ := m.runSlash("/mcp"); !ok || sentQuery(sent, "mcp", "") || m.CtlMenu().Kind != "picker" {
		t.Fatalf("bare /mcp: sent %+v menu %+v", sent, m.CtlMenu())
	}

	sent = nil
	m.Update(InMsg{wire.Result{Query: "mcp", Output: "trusted 1 project MCP server(s) in this folder"}})
	if !sentQuery(sent, "mcp_untrusted", "") || !sentQuery(sent, "inventory", "") {
		t.Fatalf("a trust did not refresh: %+v", sent)
	}
	m.Update(InMsg{wire.Result{Query: "mcp_untrusted", Output: ""}})
	if got := m.CtlState().MCPUntrusted; got != "" {
		t.Fatalf("note kept after trust: %q", got)
	}
}
