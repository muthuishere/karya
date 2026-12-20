package ui

import (
	"encoding/json"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/muthuishere/karya/term/internal/wire"
)

// inventory mirrors the server's inventory query (core/server/inventory.go).
type inventory struct {
	Model    string `json:"model"`
	Window   int    `json:"window"`
	Used     int    `json:"used"`
	Compacts int    `json:"compacts"`
	Agent    bool   `json:"agent"`
	Parts    []struct {
		Name   string `json:"name"`
		Tokens int    `json:"tokens"`
	} `json:"parts"`
	Tools []struct {
		Name, Source, Tier, Desc string
		Tokens                   int
	} `json:"tools"`
	Skills []struct{ Name, Desc string } `json:"skills"`
	MCP    []struct {
		Name, Status string
		Tools        int
		Tokens       int
	} `json:"mcp"`
}

var partColors = []string{"#D97757", "#6A9BCC", "#C792EA", "#82AAFF", "#C3E88D"}

// openContext opens the context panel on tab (0 overview, 1 skills, 2 mcp,
// 3 tools) and asks the server for the inventory.
func (m *Model) openContext(tab int) {
	m.pick = &picker{title: "Context", loading: true, tab: tab,
		tabs: []string{"Overview", "Skills", "MCP", "Tools"}}
	m.pickQuery = "inventory"
	m.cfg.Send(wire.Query{Name: "inventory"})
}

// fillContext turns the inventory JSON into the panel's header and tabs.
func (p *picker) fillContext(m *Model, out string) error {
	var inv inventory
	if err := json.Unmarshal([]byte(out), &inv); err != nil {
		return fmt.Errorf("context: %w", err)
	}
	m.usage.Window = inv.Window // 0 = unknown for the session's model
	p.header = func(w int) []string { return inv.header(w) }

	var over []pickItem
	for _, pt := range inv.Parts {
		over = append(over, pickItem{label: pt.Name, detail: "~" + short(pt.Tokens) + " tokens", group: "Estimated split"})
	}
	if inv.Agent {
		over = append(over, pickItem{label: "This model is an agent (ACP/CLI)", detail: "it brings its own prompt and tools", group: "Note"})
	}
	over = append(over,
		pickItem{label: "skills", detail: fmt.Sprint(len(inv.Skills)), group: "Available"},
		pickItem{label: "MCP servers", detail: fmt.Sprint(len(inv.MCP)), group: "Available"},
		pickItem{label: "tools", detail: fmt.Sprint(len(inv.Tools)), group: "Available"})
	if inv.Compacts > 0 {
		over = append(over, pickItem{label: "compacts at", detail: short(inv.Compacts) + " tokens", group: "Available"})
	}

	var skills []pickItem
	for _, s := range inv.Skills {
		skills = append(skills, pickItem{label: s.Name, detail: s.Desc, value: s.Name})
	}
	var mcp []pickItem
	for _, s := range inv.MCP {
		detail := fmt.Sprintf("%s · %d tools · ~%s tokens sent", s.Status, s.Tools, short(s.Tokens))
		if s.Status == "untrusted" { // a project server held back (core/server/mcptrust.go)
			detail = "untrusted: review with /mcp list, then /mcp trust"
		}
		mcp = append(mcp, pickItem{label: s.Name, detail: detail})
	}
	if len(mcp) == 0 {
		mcp = []pickItem{{label: "no MCP servers configured", detail: ".mcp.json, opencode.json, ~/.claude.json, ~/.config/opencode/opencode.json, or an extension's .mcp.json"}}
	}
	var tools []pickItem
	for _, t := range inv.Tools {
		tier := t.Tier
		if tier == "" {
			tier = "registered"
		}
		tools = append(tools, pickItem{label: t.Name, detail: fmt.Sprintf("~%s · %s", short(t.Tokens), t.Desc), group: t.Source + " · " + tier})
	}
	// Group tools by source+tier, keeping names sorted inside a group.
	grouped := map[string][]pickItem{}
	var order []string
	for _, t := range tools {
		if _, ok := grouped[t.group]; !ok {
			order = append(order, t.group)
		}
		grouped[t.group] = append(grouped[t.group], t)
	}
	tools = tools[:0]
	for _, g := range order {
		tools = append(tools, grouped[g]...)
	}

	p.sets = [][]pickItem{over, skills, mcp, tools}
	p.loading = false
	p.onPick = func(m *Model, it pickItem) tea.Cmd {
		if p.tab == 1 && it.value != "" { // a skill: start a message that uses it
			m.comp.SetValue("use the " + it.value + " skill to ")
			m.comp.CursorEnd()
		}
		return nil
	}
	p.setTab(p.tab)
	return nil
}

// header is the usage bar: one coloured run per part, then free space.
func (inv inventory) header(w int) []string {
	title := lipgloss.NewStyle().Bold(true).Render(inv.Model)
	if inv.Window == 0 {
		return []string{title, dim.Render("context window unknown for this model")}
	}
	used := inv.Used
	pct := used * 100 / inv.Window
	line := fmt.Sprintf("%s  %s / %s tokens · %d%%", title, short(used), short(inv.Window), pct)
	if used == 0 {
		line = fmt.Sprintf("%s  window %s tokens · no context reported yet", title, short(inv.Window))
	}
	barW := max(10, w-2)
	var bar strings.Builder
	cells := 0
	known := 0
	for i, pt := range inv.Parts {
		n := pt.Tokens * barW / inv.Window
		if n == 0 && pt.Tokens > 0 {
			n = 1
		}
		if cells+n > barW {
			n = barW - cells
		}
		bar.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(partColors[i%len(partColors)])).Render(strings.Repeat("█", n)))
		cells += n
		known += pt.Tokens
	}
	if used > known { // reported but not split (agents)
		n := min(barW-cells, (used-known)*barW/inv.Window)
		bar.WriteString(lipgloss.NewStyle().Foreground(accent).Render(strings.Repeat("█", n)))
		cells += n
	}
	if inv.Compacts > 0 {
		at := inv.Compacts * barW / inv.Window
		if at > cells && at < barW {
			bar.WriteString(dim.Render(strings.Repeat("░", at-cells) + "┃"))
			cells = at + 1
		}
	}
	bar.WriteString(dim.Render(strings.Repeat("░", max(0, barW-cells))))
	var legend []string
	for i, pt := range inv.Parts {
		legend = append(legend, lipgloss.NewStyle().Foreground(lipgloss.Color(partColors[i%len(partColors)])).Render("■ ")+pt.Name+dim.Render(" ~"+short(pt.Tokens)))
	}
	if inv.Compacts > 0 {
		legend = append(legend, dim.Render("┃ compacts at "+short(inv.Compacts)))
	}
	return []string{line, bar.String(), strings.Join(legend, "   ")}
}
