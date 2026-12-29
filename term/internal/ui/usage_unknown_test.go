package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

// Turns that reported no tokens read as unknown, never as "0 in · 0 out", and
// failed calls are counted.
func TestUsageReportUnknownAndFailed(t *testing.T) {
	m, _ := newM(t, Config{Model: "opencode/default", Folder: "proj"}, 120, 40)
	typeIn(m, "/usage")
	m.Update(kp("enter"))
	m.Update(InMsg{wire.Result{Query: "usage", Output: `{"period":"today","scope":"folder","calls":2,"failed":1,"unknown":3,"cost_status":"unknown","by_model":[],"by_role":[]}`}})
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "tokens unknown") || !strings.Contains(v, "2 calls · 1 failed · 3 with unknown tokens") || strings.Contains(v, "0 in · 0 out") {
		t.Fatalf("overview:\n%s", v)
	}
}

// The session's own panel, from a turn whose usage frame carried no tokens.
func TestUsageLocalPanelUnknownTokens(t *testing.T) {
	m, _ := newM(t, Config{Model: "opencode/default", Folder: "proj"}, 120, 40)
	m.Update(InBatch{
		wire.Queued{Position: 0, Prompt: "hi"},
		wire.Usage{Model: "opencode/default"},
		wire.Done{},
	})
	typeIn(m, "/usage")
	m.Update(kp("enter"))
	m.Update(InMsg{wire.Result{Query: "usage", Error: true, Output: "unknown query: usage"}})
	// Tabs: Overview, Tools, Turns, Models. The header is on each.
	for tab, row := range []string{"context now", "nothing yet", "#1", "1 calls"} {
		v := ansi.Strip(m.ViewString())
		if !strings.Contains(v, row) || !strings.Contains(v, "tokens unknown") || strings.Contains(v, "0 in · 0 out") {
			t.Fatalf("tab %d (%s):\n%s", tab, row, v)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	}
}
