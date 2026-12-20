package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

func footer(m *Model) string { return ansi.Strip(m.statusLine()) }

// A known window shows the gauge; an unknown one shows the count alone,
// and a later frame with no window never borrows the earlier one.
func TestFooterUnknownWindowNoPercent(t *testing.T) {
	m := New(Config{Model: "openrouter/cohere/north-mini-code:free"})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	m.Update(InMsg{wire.Usage{Input: 2200, Context: 55_400}})
	if f := footer(m); !strings.Contains(f, "55.4k") || strings.Contains(f, "%") || strings.Contains(f, "▰") || strings.Contains(f, "▱") {
		t.Fatalf("unknown window: %q", f)
	}
	m.Update(InMsg{wire.Usage{Context: 55_400, Window: 256_000}})
	if f := footer(m); !strings.Contains(f, "55.4k (21%)") {
		t.Fatalf("known window: %q", f)
	}
	m.Update(InMsg{wire.Usage{Context: 56_000}}) // this model's window is unknown
	if f := footer(m); strings.Contains(f, "%") {
		t.Fatalf("window carried into a frame without one: %q", f)
	}
	m.Update(InMsg{wire.Usage{Input: 900}}) // the provider reported no context this turn
	if f := footer(m); strings.Contains(f, "56.0k") || strings.Contains(f, "56k") {
		t.Fatalf("stale context shown: %q", f)
	}
}

// /model drops the old model's window and context; the next frame brings
// the new model's.
func TestFooterModelSwitchResetsWindow(t *testing.T) {
	m := New(Config{Model: "one/m1"})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	m.Update(InMsg{wire.Usage{Context: 64_000, Window: 128_000}})
	if f := footer(m); !strings.Contains(f, "(50%)") {
		t.Fatalf("before: %q", f)
	}
	m.Update(InMsg{wire.Result{Query: "model", Output: "one/m1 → one/m2; next turn uses it"}})
	if m.usage.Model != "one/m2" || m.usage.Window != 0 || strings.Contains(footer(m), "%") {
		t.Fatalf("after switch: model %q window %d footer %q", m.usage.Model, m.usage.Window, footer(m))
	}
	m.Update(InMsg{wire.Usage{Context: 64_000, Window: 256_000}})
	if f := footer(m); !strings.Contains(f, "(25%)") {
		t.Fatalf("new window: %q", f)
	}
	// The inventory states the session model's window, unknown included.
	m.countInventory(`{"window":0,"mcp":[{"Name":"a","Status":"connected"},{"Name":"b","Status":"failed"}]}`)
	if m.usage.Window != 0 || m.invMCP != 1 {
		t.Fatalf("inventory: window %d mcp %d", m.usage.Window, m.invMCP)
	}
}

// Turns, tools and their time span restart with the session (/clear,
// /resume); tools count finished calls in both the total and the split.
func TestFooterCountsPerSession(t *testing.T) {
	m := New(Config{Model: "a/x"})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	for _, r := range "hi" {
		m.Update(kp(string(r)))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(InBatch{wire.ToolCall{ID: "1", Name: "read"}, wire.ToolCall{ID: "2", Name: "read"}, wire.ToolResult{ID: "1", OK: true}, wire.Usage{Context: 1000, Window: 10_000}})
	if f := footer(m); !strings.Contains(f, "1 tools (read×1)") || !strings.Contains(f, "1 turns in ") {
		t.Fatalf("counts: %q", f)
	}
	m.Update(InMsg{wire.Queued{Position: 0, Prompt: "from elsewhere"}}) // another terminal's turn
	if f := footer(m); !strings.Contains(f, "2 turns in ") {
		t.Fatalf("remote turn: %q", f)
	}
	m.clear()
	if f := footer(m); strings.Contains(f, "tools") || strings.Contains(f, "turns") || strings.Contains(f, "1.0k") {
		t.Fatalf("after /clear: %q", f)
	}
	m.Update(InBatch{wire.ToolResult{ID: "2", OK: true}, wire.Usage{Context: 2000, Window: 10_000}})
	for _, r := range "/resume old" {
		m.Update(kp(string(r)))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if f := footer(m); strings.Contains(f, "tools") || strings.Contains(f, "2.0k") {
		t.Fatalf("after /resume: %q", f)
	}
}

// Compaction makes the shown size stale: it is dropped until the turn's
// usage reports the smaller context.
func TestFooterCompactionDropsStaleContext(t *testing.T) {
	m := New(Config{Model: "a/x"})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	m.Update(InMsg{wire.Usage{Context: 110_000, Window: 128_000}})
	m.Update(InMsg{wire.Compacted{Summary: "s"}})
	if f := footer(m); strings.Contains(f, "110") || strings.Contains(f, "%") {
		t.Fatalf("after compaction: %q", f)
	}
	m.Update(InMsg{wire.Usage{Context: 20_000, Window: 128_000}})
	if f := footer(m); !strings.Contains(f, "20.0k (15%)") && !strings.Contains(f, "20k (15%)") {
		t.Fatalf("after the turn: %q", f)
	}
}

// A /resume replays the session's buffered events: they are drawn and the
// last usage is shown, but they are not counted as turns or tool calls in
// the span the footer's clock measures.
func TestFooterReplayNotCounted(t *testing.T) {
	m := New(Config{Model: "a/x"})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	old := wire.Header{Replay: true}
	m.Update(InBatch{
		wire.Queued{Header: old, Position: 0, Prompt: "earlier"},
		wire.ToolCall{Header: old, ID: "1", Name: "read"},
		wire.ToolResult{Header: old, ID: "1", OK: true},
		wire.Usage{Header: old, Context: 3000, Window: 10_000},
		wire.Done{Header: old},
	})
	f := footer(m)
	if strings.Contains(f, "turns") || strings.Contains(f, "tools") || !strings.Contains(f, "3.0k (30%)") {
		t.Fatalf("replay: %q", f)
	}
}

func TestProviderItemsNoDanglingSeparator(t *testing.T) {
	out := strings.Join([]string{
		"default anthropic/claude-sonnet",
		"✓ agy",
		"✓ anthropic  ANTHROPIC_API_KEY",
		"✗ openai",
		"✗ openrouter  missing key",
	}, "\n")
	items := providerItems(out)
	want := map[string]string{
		"agy":        "ready",
		"anthropic":  "ready · ANTHROPIC_API_KEY",
		"openai":     "not ready",
		"openrouter": "not ready · missing key",
	}
	for _, it := range items {
		if exp, ok := want[it.value]; ok {
			if it.detail != exp {
				t.Errorf("provider %q detail = %q; want %q", it.value, it.detail, exp)
			}
			delete(want, it.value)
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing providers: %v", want)
	}
}

func TestFooterToolBreakdownShowsAllOrMore(t *testing.T) {
	m := New(Config{Model: "a/x"})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	// 2 distinct tools: both must appear.
	m.Update(InBatch{
		wire.ToolCall{ID: "1", Name: "read"}, wire.ToolResult{ID: "1", OK: true},
		wire.ToolCall{ID: "2", Name: "bash"}, wire.ToolResult{ID: "2", OK: true},
	})
	if f := footer(m); !strings.Contains(f, "2 tools (bash×1, read×1)") {
		t.Fatalf("2 tools footer = %q", f)
	}

	// 4 distinct tools: top 3 + "+1 more".
	m.Update(InBatch{
		wire.ToolCall{ID: "3", Name: "edit"}, wire.ToolResult{ID: "3", OK: true},
		wire.ToolCall{ID: "4", Name: "glob"}, wire.ToolResult{ID: "4", OK: true},
	})
	if f := footer(m); !strings.Contains(f, "4 tools (bash×1, edit×1, glob×1, +1 more)") {
		t.Fatalf("4 tools footer = %q", f)
	}

	// Higher counts sort first.
	m.Update(InBatch{
		wire.ToolCall{ID: "5", Name: "read"}, wire.ToolResult{ID: "5", OK: true},
		wire.ToolCall{ID: "6", Name: "read"}, wire.ToolResult{ID: "6", OK: true},
		wire.ToolCall{ID: "7", Name: "glob"}, wire.ToolResult{ID: "7", OK: true},
	})
	if f := footer(m); !strings.Contains(f, "7 tools (read×3, glob×2, bash×1, +1 more)") {
		t.Fatalf("7 tools footer = %q", f)
	}
}
