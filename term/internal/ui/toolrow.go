package ui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

// toolRow is one row per call, same shape for bash, edit and any MCP tool.
// A patch block is drawn inside the row for edit / apply_patch only.
type toolRow struct {
	call   wire.ToolCall
	result *wire.ToolResult
}

var (
	toolName = lipgloss.NewStyle().Bold(true)
	dim      = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	okStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	errStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	addStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	delStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	hunkSty  = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
)

const maxPatchLines = 24

func hasPatch(name string) bool { return name == "edit" || name == "apply_patch" }

func (r *toolRow) render(width int) []string {
	mark, tail := dim.Render("◌"), dim.Render("running")
	if r.result != nil {
		if r.result.OK {
			mark, tail = okStyle.Render("●"), dim.Render(fmt.Sprintf("%dms", r.result.Elapsed))
		} else {
			mark, tail = errStyle.Render("●"), errStyle.Render("failed")
			if r.result.Output == "interrupted" {
				mark, tail = dim.Render("●"), dim.Render("interrupted")
			}
		}
	}
	head := mark + " " + toolName.Render(r.call.Name) + "  " + r.call.Summary
	head = ansi.Truncate(head, width-ansi.StringWidth(tail)-2, "…") + "  " + tail
	lines := []string{head}
	if hasPatch(r.call.Name) && r.call.Patch != "" {
		pl := strings.Split(strings.TrimRight(r.call.Patch, "\n"), "\n")
		extra := 0
		if len(pl) > maxPatchLines {
			extra = len(pl) - maxPatchLines
			pl = pl[:maxPatchLines]
		}
		for _, l := range pl {
			l = ansi.Truncate(l, width-4, "…")
			switch {
			case strings.HasPrefix(l, "+"):
				l = addStyle.Render(l)
			case strings.HasPrefix(l, "-"):
				l = delStyle.Render(l)
			case strings.HasPrefix(l, "@@"):
				l = hunkSty.Render(l)
			default:
				l = dim.Render(l)
			}
			lines = append(lines, dim.Render("  │ ")+l)
		}
		if extra > 0 {
			lines = append(lines, dim.Render(fmt.Sprintf("  │ … %d more lines", extra)))
		}
	}
	if r.result != nil && r.result.OK {
		lines = withImages(lines, r.call.Summary+"\n"+r.result.Output, width)
	}
	if r.result != nil && !r.result.OK && r.result.Output != "" {
		lines = append(lines, errStyle.Render("  └ "+ansi.Truncate(firstLine(r.result.Output), width-4, "…")))
	}
	return lines
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
