package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

func footerModel(t *testing.T, model string) *Model {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KARYA_CROSSMEM", "off")
	t.Setenv("KARYA_WEB", "off")
	m := New(Config{Model: model})
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 30})
	return m
}

// The footer's context number and gauge for a table of (context, window):
// the percentage is integer context*100/window, no % at all when the window
// is unknown, and nothing when the context is unknown.
func TestFooterContextTable(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ctx, window   int
		want, notWant []string
	}{
		{"unknown window", 1200, 0, []string{"1.2k"}, []string{"%", "▰", "▱"}},
		{"small number", 999, 0, []string{"999"}, []string{"%", "k"}},
		{"exactly 1k", 1000, 10_000, []string{"1.0k (10%)"}, nil},
		{"half", 100_000, 200_000, []string{"100.0k (50%)", "▰▰▰▱▱▱"}, nil},
		{"rounds down", 1999, 10_000, []string{"2.0k (19%)"}, nil},
		{"full", 128_000, 128_000, []string{"(100%)", "▰▰▰▰▰▰"}, []string{"▱"}},
		{"over the window", 300_000, 200_000, []string{"(150%)", "▰▰▰▰▰▰"}, []string{"▱"}},
		{"tiny of a big window", 500, 1_000_000, []string{"500 (0%)", "▱▱▱▱▱▱"}, []string{"▰"}},
		{"unknown context", 0, 200_000, nil, []string{"%", "▰", "▱"}},
		{"nothing known", 0, 0, nil, []string{"%", "▰", "▱"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := footerModel(t, "p/m")
			m.Update(InMsg{wire.Usage{Context: tc.ctx, Window: tc.window}})
			f := footer(m)
			for _, w := range tc.want {
				if !strings.Contains(f, w) {
					t.Errorf("footer lacks %q: %q", w, f)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(f, w) {
					t.Errorf("footer has %q: %q", w, f)
				}
			}
		})
	}
}

// A sequence of usage frames: each frame replaces the last (no stale
// context, no borrowed window), a model in the frame updates the header's
// model, and a frame without one keeps it.
func TestFooterUsageSequence(t *testing.T) {
	m := footerModel(t, "one/m1")
	steps := []struct {
		u             wire.Usage
		want, notWant string
		model         string
	}{
		{wire.Usage{Context: 64_000, Window: 128_000}, "64.0k (50%)", "", "one/m1"},
		{wire.Usage{Model: "one/m2", Context: 64_000, Window: 256_000}, "64.0k (25%)", "(50%)", "one/m2"},
		{wire.Usage{Context: 70_000}, "70.0k", "%", "one/m2"},                            // m2's window unknown this time: none borrowed
		{wire.Usage{Input: 300, Output: 2}, "", "70.0k", "one/m2"},                       // unreported (ACP/exec): no stale number
		{wire.Usage{Context: 10_000, Window: 100_000}, "10.0k (10%)", "70.0k", "one/m2"}, // known again
	}
	for i, s := range steps {
		m.Update(InMsg{s.u})
		f := footer(m)
		if s.want != "" && !strings.Contains(f, s.want) {
			t.Errorf("step %d: footer lacks %q: %q", i, s.want, f)
		}
		if s.notWant != "" && strings.Contains(f, s.notWant) {
			t.Errorf("step %d: footer has %q: %q", i, s.notWant, f)
		}
		if m.usage.Model != s.model {
			t.Errorf("step %d: model %q, want %q", i, m.usage.Model, s.model)
		}
	}
}

// A sub-agent's usage goes to its block, never the main footer: the main
// context and window stay what the main loop reported.
func TestFooterIgnoresChildUsage(t *testing.T) {
	m := footerModel(t, "a/x")
	m.Update(InMsg{wire.Usage{Context: 30_000, Window: 100_000}})
	m.Update(InBatch{
		wire.ToolCall{ID: "t1", Name: "task", Summary: "explore"},
		wire.ChildUsage{Parent: "t1", Input: 90_000, Output: 10},
		wire.ChildUsage{Parent: "unknown-call", Input: 1, Output: 1},
	})
	if f := footer(m); !strings.Contains(f, "30.0k (30%)") || strings.Contains(f, "90.0k") {
		t.Fatalf("child usage reached the footer: %q", f)
	}
	if m.usage.Context != 30_000 || m.usage.Window != 100_000 {
		t.Fatalf("usage = %+v", m.usage)
	}
}

// The inventory (and the /context panel) set the session model's window;
// an unknown one clears a window learned earlier, so no % is shown.
func TestFooterInventoryWindow(t *testing.T) {
	m := footerModel(t, "a/x")
	m.Update(InMsg{wire.Usage{Context: 40_000}})
	if strings.Contains(footer(m), "%") {
		t.Fatalf("no window yet: %q", footer(m))
	}
	m.countInventory(`{"window":200000}`)
	if f := footer(m); !strings.Contains(f, "40.0k (20%)") {
		t.Fatalf("inventory window: %q", f)
	}
	m.countInventory(`{"window":0}`)
	if f := footer(m); strings.Contains(f, "%") || !strings.Contains(f, "40.0k") {
		t.Fatalf("inventory without a window: %q", f)
	}
	m.countInventory(`not json`) // a bad answer changes nothing
	if m.usage.Context != 40_000 {
		t.Fatalf("bad inventory changed usage: %+v", m.usage)
	}
	p := &picker{}
	if err := p.fillContext(m, `{"window":100000}`); err != nil {
		t.Fatal(err)
	}
	if f := footer(m); !strings.Contains(f, "40.0k (40%)") {
		t.Fatalf("/context window: %q", f)
	}
}

// Switching to the same model keeps the numbers; to another drops them.
func TestFooterSetModel(t *testing.T) {
	m := footerModel(t, "a/x")
	m.Update(InMsg{wire.Usage{Context: 5000, Window: 10_000}})
	m.setModel("a/x")
	if m.usage.Context != 5000 || m.usage.Window != 10_000 {
		t.Fatalf("same model dropped usage: %+v", m.usage)
	}
	m.setModel("a/y")
	if m.usage.Context != 0 || m.usage.Window != 0 || m.usage.Model != "a/y" {
		t.Fatalf("other model kept usage: %+v", m.usage)
	}
	if f := footer(m); strings.Contains(f, "5.0k") || strings.Contains(f, "%") {
		t.Fatalf("footer after switch: %q", f)
	}
}

func TestShortAndMiniBar(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{{0, "0"}, {999, "999"}, {1000, "1.0k"}, {1049, "1.0k"}, {55_400, "55.4k"}, {200_000, "200.0k"}} {
		if got := short(tc.n); got != tc.want {
			t.Errorf("short(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
	for _, tc := range []struct {
		pct        int
		full, rest int
	}{{-5, 0, 6}, {0, 0, 6}, {8, 0, 6}, {9, 1, 5}, {50, 3, 3}, {99, 6, 0}, {100, 6, 0}, {250, 6, 0}} {
		b := ansi.Strip(miniBar(tc.pct, lipgloss.Color("1")))
		if strings.Count(b, "▰") != tc.full || strings.Count(b, "▱") != tc.rest {
			t.Errorf("miniBar(%d) = %q, want %d full %d empty", tc.pct, b, tc.full, tc.rest)
		}
	}
}
