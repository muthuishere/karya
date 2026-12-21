package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// There is one cursor: the terminal's own, put where typing goes. Drawing one
// and hiding the terminal's is not enough: Bubble Tea hides it once, and
// whatever shows it again (a multiplexer reattaching a pane) left two.

// ownShape is the terminal's cursor as the user set it up. Bubble Tea maps
// this shape, not blinking, to 0, "the default", and so never sends one; it
// does send "blinking block", and does not take that back on exit.
const ownShape tea.CursorShape = -1

// resetCursorShape undoes a cursor shape left by a program that had the
// screen (an editor, karya-connect).
var resetCursorShape = tea.Raw(ansi.SetCursorStyle(0))

// cursor is the terminal's cursor for the screen ViewString last drew: at
// the end of a picker's search line, else in the input. It is nil where keys
// choose or scroll instead of typing: a sub-agent's view, and a prompt's
// options until an answer is typed.
func (m *Model) cursor() *tea.Cursor {
	var x, y int
	switch {
	case m.pick != nil:
		x = margin + 2 + m.widths.StringWidth(m.pick.search) // the box's border and padding
		y = m.pickTop + m.pick.searchRow
	case m.focus != nil:
		return nil
	case m.ask != nil && m.comp.Value() == "" && len(m.askOptions()) > 0:
		return nil
	default:
		c := m.comp.Cursor()
		if c == nil {
			return nil
		}
		// The input counts an emoji's cells its own way; what is on screen
		// is Bubble Tea's count.
		li := m.comp.LineInfo()
		line := []rune(strings.Split(m.comp.Value(), "\n")[m.comp.Line()])
		before := string(line[li.StartColumn : li.StartColumn+li.ColumnOffset])
		x = margin + 3 + m.widths.StringWidth(m.comp.Prompt+before) // the panel's bar
		y = m.compTop + 1 + c.Y                                     // and its top padding
	}
	if y < 0 || y >= m.h {
		return nil // a window too short to show it
	}
	c := tea.NewCursor(min(x, m.outer-1), y)
	c.Shape, c.Blink = ownShape, false
	return c
}

// inputView draws the input, scrolled to its cursor. The input scrolls by
// itself only on a key, not when its text is set or the window changes.
func (m *Model) inputView() string {
	v := m.comp.View()
	if c := m.comp.Cursor(); c != nil && (c.Y < 0 || c.Y >= m.comp.Height()) {
		m.comp, _ = m.comp.Update(nil)
		v = m.comp.View()
	}
	return v
}

// gotMode follows Bubble Tea's choice of how to count cells: by grapheme on
// a terminal that knows mode 2027, else by code point.
func (m *Model) gotMode(r tea.ModeReportMsg) {
	if r.Mode == ansi.ModeUnicodeCore && (r.Value == ansi.ModeReset || r.Value == ansi.ModeSet || r.Value == ansi.ModePermanentlySet) {
		m.widths = ansi.GraphemeWidth
	}
}
