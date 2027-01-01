package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/muthuishere/karya/term/internal/wire"
)

// showHistory draws the saved conversation of a resumed session. Only text:
// no turn starts, nothing asks, nothing is counted.
func (m *Model) showHistory(h wire.History) {
	for _, l := range h.Lines {
		switch l.Role {
		case "user":
			m.tr.addUser(l.Text)
		case "assistant":
			m.tr.flush()
			m.tr.appendText(l.Text)
			m.tr.flush()
		case "tool":
			m.tr.addNote("tool: " + l.Text)
		default:
			m.tr.addNote(l.Text)
		}
	}
	if h.Note != "" { // the attach at start: Config.Prompt may go now
		m.tr.addNote(h.Note)
		m.promptDue = true
	}
}

// initialPromptMsg sends Config.Prompt when no saved history is coming.
type initialPromptMsg struct{}

// sendInitialPrompt submits Config.Prompt once (karya continue "<prompt>").
func (m *Model) sendInitialPrompt() tea.Cmd {
	text := strings.TrimSpace(m.cfg.Prompt)
	if !m.promptDue || m.promptSent || text == "" {
		return nil
	}
	m.promptSent = true
	if m.ask != nil { // the resumed turn is asking: Enter there would answer it
		m.comp.SetValue(text)
		return nil
	}
	if handled, cmd := m.runSlash(text); handled {
		return cmd
	}
	return m.submitText(text)
}
