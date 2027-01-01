package ui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// theme is one colour set for the whole screen. Accent drives the
// input bar, highlights and the working shimmer; the rest are surfaces.
type theme struct {
	Name, Desc string
	Accent     string // brand colour
	Glow       string // brightest highlight (shimmer peak, "just sent")
	Soft       string // the accent at rest (idle input bar)
	Panel      string // input panel background
	Footer     string // footer bar background
	UserBg     string // band behind your sent messages
	Sub        string // sub-agents
	Mode       string // "Default" in the info line
	Select     string // mouse selection background
}

// themes: Karya first (the default, in the logo's orange), then the alternatives.
var themes = []theme{
	{Name: "karya", Desc: "Karya: the logo's orange on warm dark",
		Accent: logoColor, Glow: "#FFE0BF", Soft: "#7A3D14", Panel: "#1B1814", Footer: "#16130F", UserBg: "#2E2924", Sub: "#E8B86A", Mode: "#F3B75A", Select: "#4A3420"},
	{Name: "calm", Desc: "Calm: soft teal with a warm amber glow",
		Accent: "#5EC4B6", Glow: "#FFD9A0", Soft: "#2F6B64", Panel: "#1F272B", Footer: "#182024", UserBg: "#22323A", Sub: "#E8B86A", Mode: "#8FD3C8", Select: "#2C4A52"},
	{Name: "claude", Desc: "Terracotta, like Claude Code",
		Accent: "#D97757", Glow: "#FFE3D6", Soft: "#6B4538", Panel: "#262626", Footer: "#1C1C1C", UserBg: "#303030", Sub: "#C792EA", Mode: "#6A9BCC", Select: "#3E4A6B"},
	{Name: "opencode", Desc: "Peach and blue, like opencode",
		Accent: "#FAB283", Glow: "#FFE8D4", Soft: "#6E5040", Panel: "#141414", Footer: "#0A0A0A", UserBg: "#1E1E1E", Sub: "#9D7CD8", Mode: "#5C9CF5", Select: "#2A3550"},
	{Name: "grok", Desc: "Black and white with a cool edge, like Grok",
		Accent: "#E6E6E6", Glow: "#FFFFFF", Soft: "#4A4F57", Panel: "#111214", Footer: "#08090A", UserBg: "#1B1D21", Sub: "#8AB4F8", Mode: "#A8C7FA", Select: "#2B3240"},
	{Name: "dawn", Desc: "Dawn: rose and peach, gentle and warm",
		Accent: "#F2A7A0", Glow: "#FFF0E0", Soft: "#7A4F4C", Panel: "#2A2328", Footer: "#211B20", UserBg: "#3A2C33", Sub: "#B9A4F2", Mode: "#F7C8A8", Select: "#4A3440"},
	{Name: "ocean", Desc: "Ocean: clear blue, quiet and focused",
		Accent: "#6CB6FF", Glow: "#DDF0FF", Soft: "#2E4F73", Panel: "#1C2430", Footer: "#151C26", UserBg: "#223047", Sub: "#F0B866", Mode: "#9CCBFF", Select: "#2B4466"},
	{Name: "forest", Desc: "Forest: moss green and sand",
		Accent: "#8CC084", Glow: "#F1F5D8", Soft: "#3D5C3A", Panel: "#1F261F", Footer: "#181E18", UserBg: "#28362A", Sub: "#E0B97A", Mode: "#B5D9A7", Select: "#33503A"},
	{Name: "mono", Desc: "Mono: greys only, no colour",
		Accent: "#D0D0D0", Glow: "#FFFFFF", Soft: "#5A5A5A", Panel: "#262626", Footer: "#1C1C1C", UserBg: "#303030", Sub: "#BBBBBB", Mode: "#E0E0E0", Select: "#444444"},
}

var (
	cur      = themes[0]
	glow     color.Color
	soft     color.Color
	userBg   color.Color
	selectBg color.Color
	modeCol  color.Color
	pulse    []string
)

func init() { applyTheme(themes[0]) }

// applyTheme sets every package colour from t.
func applyTheme(t theme) {
	cur = t
	accent = lipgloss.Color(t.Accent)
	glow = lipgloss.Color(t.Glow)
	soft = lipgloss.Color(t.Soft)
	panelBg = lipgloss.Color(t.Panel)
	footerBg = lipgloss.Color(t.Footer)
	userBg = lipgloss.Color(t.UserBg)
	selectBg = lipgloss.Color(t.Select)
	modeCol = lipgloss.Color(t.Mode)
	subStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(t.Sub)).Bold(true)
	partColors[0] = t.Accent
	pulse = ramp(t.Soft, t.Accent, 5)
}

// ramp is a there-and-back blend from a to b in n steps (the working pulse).
func ramp(a, b string, n int) []string {
	var ar, ag, ab, br, bg, bb int
	fmt.Sscanf(a, "#%02x%02x%02x", &ar, &ag, &ab)
	fmt.Sscanf(b, "#%02x%02x%02x", &br, &bg, &bb)
	var up []string
	for i := 0; i < n; i++ {
		f := float64(i) / float64(n-1)
		mix := func(x, y int) int { return x + int(f*float64(y-x)) }
		up = append(up, fmt.Sprintf("#%02X%02X%02X", mix(ar, br), mix(ag, bg), mix(ab, bb)))
	}
	out := append([]string{}, up...)
	for i := n - 2; i > 0; i-- {
		out = append(out, up[i])
	}
	return out
}

func themeByName(name string) (theme, bool) {
	for _, t := range themes {
		if t.Name == name {
			return t, true
		}
	}
	return theme{}, false
}

// tuiConfig is ~/.karya/tui.json: terminal preferences.
type tuiConfig struct {
	Theme string `json:"theme,omitempty"`
}

func tuiConfigPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karya", "tui.json")
}

// LoadTheme applies the saved theme (call before New).
func LoadTheme() {
	var c tuiConfig
	if b, err := os.ReadFile(tuiConfigPath()); err == nil && json.Unmarshal(b, &c) == nil {
		if t, ok := themeByName(c.Theme); ok {
			applyTheme(t)
		}
	}
}

func saveTheme(name string) error {
	var c tuiConfig
	if b, err := os.ReadFile(tuiConfigPath()); err == nil {
		json.Unmarshal(b, &c)
	}
	c.Theme = name
	b, _ := json.MarshalIndent(c, "", "  ")
	os.MkdirAll(filepath.Dir(tuiConfigPath()), 0o700)
	return os.WriteFile(tuiConfigPath(), b, 0o600)
}

// restyle redraws everything in the current theme.
func (m *Model) restyle() {
	m.comp.SetStyles(composerStyles())
	m.tr.restyle()
	if m.focus != nil {
		m.refreshFocus()
	}
}

// openThemes lists the themes; moving the cursor previews one live, enter
// keeps it (saved to ~/.karya/tui.json), esc goes back.
func (m *Model) openThemes() {
	orig := cur
	var items []pickItem
	at := 0
	for i, t := range themes {
		sw := lipgloss.NewStyle().Foreground(lipgloss.Color(t.Accent)).Render("███") +
			lipgloss.NewStyle().Foreground(lipgloss.Color(t.Glow)).Render("█") +
			lipgloss.NewStyle().Foreground(lipgloss.Color(t.Sub)).Render("█")
		items = append(items, pickItem{label: sw + "  " + t.Name, detail: t.Desc, value: t.Name, current: t.Name == orig.Name})
		if t.Name == orig.Name {
			at = i
		}
	}
	p := &picker{title: "Theme", items: items, cursor: at}
	p.onPick = func(m *Model, it pickItem) tea.Cmd {
		t, _ := themeByName(it.value)
		applyTheme(t)
		m.restyle()
		if err := saveTheme(t.Name); err != nil {
			m.tr.addErr("theme: " + err.Error())
		} else {
			m.tr.addNote("theme: " + t.Name + " (saved)")
		}
		return nil
	}
	p.onMove = func(m *Model, it pickItem) {
		if t, ok := themeByName(it.value); ok {
			applyTheme(t)
			m.restyle()
		}
	}
	p.onCancel = func(m *Model) {
		applyTheme(orig)
		m.restyle()
	}
	m.pick = p
}
