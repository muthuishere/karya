package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestStatusLineShowsWorktree(t *testing.T) {
	m := New(Config{Dir: "/src/proj-wt-pr-12", Worktree: &WorktreeInfo{Name: "pr-12", Path: "/src/proj-wt-pr-12", Branch: "pr-12"}})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if got := ansi.Strip(m.statusLine()); !strings.Contains(got, "⎇ pr-12") || strings.Contains(got, "(pr-12)") {
		t.Fatalf("footer %q", got)
	}
	m = New(Config{Dir: "/src/x", Worktree: &WorktreeInfo{Name: "a", Branch: "b"}})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if got := ansi.Strip(m.statusLine()); !strings.Contains(got, "⎇ a (b)") {
		t.Fatalf("footer %q", got)
	}
	m = New(Config{Dir: "/src/x"})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if strings.Contains(ansi.Strip(m.statusLine()), "⎇") {
		t.Fatal("worktree tag without a worktree")
	}
}
