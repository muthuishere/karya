package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

func historyModel(cfg Config) (*Model, *[]wire.Out) {
	sent := &[]wire.Out{}
	cfg.Send = func(o wire.Out) { *sent = append(*sent, o) }
	m := New(cfg)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	return m, sent
}

func submits(sent []wire.Out) (out []string) {
	for _, o := range sent {
		if s, ok := o.(wire.Submit); ok {
			out = append(out, s.Text)
		}
	}
	return out
}

var resumedHistory = wire.History{
	Header: wire.Header{Session: "s9"},
	Note:   "resumed session s9",
	Lines: []wire.PastLine{
		{Role: "user", Text: "old question"},
		{Role: "tool", Text: "bash rm -rf build"},
		{Role: "assistant", Text: "old answer"},
	},
}

// History names the session (what karya ctl status reports) and is drawn,
// without starting a turn, asking or counting anything.
func TestHistoryIsShownNotRun(t *testing.T) {
	m, sent := historyModel(Config{})
	m.Update(InMsg{In: resumedHistory})
	if m.session != "s9" || m.busy || m.ask != nil || m.toolRuns != 0 {
		t.Fatalf("session %q busy %v ask %v tools %d", m.session, m.busy, m.ask, m.toolRuns)
	}
	screen := ansi.Strip(m.ViewString())
	for _, w := range []string{"old question", "bash rm -rf build", "old answer", "resumed session s9"} {
		if !strings.Contains(screen, w) {
			t.Fatalf("screen lacks %q:\n%s", w, screen)
		}
	}
	if got := submits(*sent); len(got) != 0 {
		t.Fatalf("submitted %v", got)
	}
}

// karya continue "<prompt>" submits once, after the saved conversation is drawn.
func TestInitialPromptWaitsForHistory(t *testing.T) {
	m, sent := historyModel(Config{Prompt: "and now this", AwaitHistory: true})
	m.Init()
	m.Update(imageReadyMsg{})
	if got := submits(*sent); len(got) != 0 {
		t.Fatalf("submitted before the history: %v", got)
	}
	m.Update(InMsg{In: resumedHistory})
	m.Update(InMsg{In: resumedHistory})
	if got := submits(*sent); len(got) != 1 || got[0] != "and now this" {
		t.Fatalf("submitted %v", got)
	}
}

func TestInitialPromptWithNothingToResume(t *testing.T) {
	m, sent := historyModel(Config{Prompt: "first words"})
	m.Init()
	m.Update(initialPromptMsg{})
	m.Update(initialPromptMsg{})
	if got := submits(*sent); len(got) != 1 || got[0] != "first words" {
		t.Fatalf("submitted %v", got)
	}
}

// A /resume the server refuses leaves no session behind.
func TestRefusedResumeKeepsNoSession(t *testing.T) {
	m, _ := historyModel(Config{})
	m.switchSession("nope", "resumed nope")
	m.Update(InMsg{In: wire.Result{Query: "resume", Output: `resume: unknown session "nope"`, Error: true}})
	if m.session != "" {
		t.Fatalf("session = %q", m.session)
	}
}
