package ui

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

// pickItem is one row of a picker.
type pickItem struct {
	label, detail, group string
	value                string
	current              bool
}

// picker is a filterable popup list (command palette, model picker). While
// open it owns every key: the composer and transcript never see them.
type picker struct {
	title   string
	items   []pickItem
	filter  string
	cursor  int
	top     int
	loading bool
	onPick  func(m *Model, it pickItem) tea.Cmd
	// Optional: called as the cursor moves (live preview) and on esc.
	onMove   func(m *Model, it pickItem)
	onCancel func(m *Model)
	// Optional: lines drawn above the search line, and tabs (each with its
	// own items) switched with tab / ← →.
	header func(w int) []string
	tabs   []string
	sets   [][]pickItem
	tab    int

	search    string // the search line as last drawn, up to the cursor
	searchRow int    // its row in the box
}

func (p *picker) setTab(i int) {
	if len(p.tabs) == 0 {
		return
	}
	p.tab = (i + len(p.tabs)) % len(p.tabs)
	p.items = p.sets[p.tab]
	p.cursor, p.top, p.filter = 0, 0, ""
}

const pickerRows = 12

func (p *picker) visible() []pickItem {
	if p.filter == "" {
		return p.items
	}
	words := strings.Fields(strings.ToLower(p.filter))
	var out []pickItem
	for _, it := range p.items {
		hay := strings.ToLower(it.label + " " + it.detail + " " + it.group)
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, it)
		}
	}
	// Name matches first, then description-only matches; order kept within each.
	inLabel := func(it pickItem) bool {
		l := strings.ToLower(it.label + " " + it.group)
		for _, w := range words {
			if !strings.Contains(l, w) {
				return false
			}
		}
		return true
	}
	sort.SliceStable(out, func(i, j int) bool { return inLabel(out[i]) && !inLabel(out[j]) })
	return out
}

// key handles one key; done reports the picker closed.
func (p *picker) key(m *Model, k tea.KeyPressMsg) (done bool, cmd tea.Cmd) {
	vis := p.visible()
	before := p.cursor
	defer func() {
		if p.onMove != nil && p.cursor != before && p.cursor < len(p.visible()) {
			p.onMove(m, p.visible()[p.cursor])
		}
	}()
	switch k.String() {
	case "esc", "ctrl+c":
		if p.onCancel != nil {
			p.onCancel(m)
		}
		return true, nil
	case "tab", "right":
		if len(p.tabs) > 0 {
			p.setTab(p.tab + 1)
			return false, nil
		}
	case "shift+tab", "left":
		if len(p.tabs) > 0 {
			p.setTab(p.tab - 1)
			return false, nil
		}
	case "enter":
		if p.onPick == nil {
			return true, nil
		}
		if len(vis) == 0 {
			return false, nil
		}
		return true, p.onPick(m, vis[p.cursor])
	case "up", "ctrl+p", "ctrl+k":
		if p.cursor > 0 {
			p.cursor--
		}
	case "down", "ctrl+n", "ctrl+j":
		if p.cursor < len(vis)-1 {
			p.cursor++
		}
	case "pgup":
		p.cursor = max(0, p.cursor-pickerRows)
	case "pgdown":
		p.cursor = max(0, min(len(vis)-1, p.cursor+pickerRows))
	case "home":
		p.cursor = 0
	case "end":
		p.cursor = max(0, len(vis)-1)
	case "backspace":
		if p.filter != "" {
			r := []rune(p.filter)
			p.filter = string(r[:len(r)-1])
			p.cursor, p.top = 0, 0
		}
	default:
		if t := k.Text; t != "" {
			p.filter += t
			p.cursor, p.top = 0, 0
		}
	}
	return false, nil
}

// view draws the popup at width w.
func (p *picker) view(w int) []string {
	vis := p.visible()
	if p.cursor >= len(vis) {
		p.cursor = max(0, len(vis)-1)
	}
	if p.cursor < p.top {
		p.top = p.cursor
	}
	if p.cursor >= p.top+pickerRows {
		p.top = p.cursor - pickerRows + 1
	}
	inner := w - 4
	sel := lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(accent).Bold(true)
	head := lipgloss.NewStyle().Bold(true).Render(p.title) + dim.Render(fmt.Sprintf("  %d", len(vis)))
	shown := p.filter
	if over := ansi.StringWidth(shown) - (inner - 3); over > 0 { // keep its end, and a cell for the cursor
		shown = ansi.TruncateLeft(shown, over+1, "…")
	}
	p.search = "› " + shown
	search := lipgloss.NewStyle().Foreground(accent).Render("› ") + shown
	if p.filter == "" {
		search += dim.Render("type to search")
	}
	body := []string{head}
	if len(p.tabs) > 0 {
		var ts []string
		for i, t := range p.tabs {
			if i == p.tab {
				ts = append(ts, sel.Render(" "+t+" "))
			} else {
				ts = append(ts, dim.Render(" "+t+" "))
			}
		}
		body = []string{head + "   " + strings.Join(ts, " ")}
	}
	if p.header != nil && !p.loading {
		body = append(body, "")
		body = append(body, p.header(inner)...)
	}
	body = append(body, "")
	p.searchRow = lipgloss.Height(boxStyle.Width(w).Render(strings.Join(body, "\n"))) - 1 // a long title or header may wrap
	body = append(body, search, "")
	switch {
	case p.loading:
		body = append(body, dim.Render("  loading…"))
	case len(vis) == 0:
		body = append(body, dim.Render("  no match"))
	}
	lastGroup := ""
	if p.top > 0 && p.top < len(vis) {
		lastGroup = vis[p.top-1].group
	}
	rows := 0
	for i := p.top; i < len(vis) && rows < pickerRows; i++ {
		it := vis[i]
		if it.group != "" && it.group != lastGroup {
			body = append(body, lipgloss.NewStyle().Foreground(accent).Render(it.group))
			lastGroup = it.group
		}
		mark := "  "
		if it.current {
			mark = "● "
		}
		left := mark + it.label
		gap := inner - ansi.StringWidth(left) - ansi.StringWidth(it.detail) - 1
		line := left
		if it.detail != "" && gap > 1 {
			line += strings.Repeat(" ", gap) + it.detail
		}
		line = ansi.Truncate(line, inner, "…")
		if i == p.cursor { // pointer + bright text: keeps colours inside labels (theme swatches)
			hi := lipgloss.NewStyle().Foreground(accent).Bold(true)
			ptr := "❯ "
			if it.current {
				ptr = "❯●"
			}
			line = hi.Render(ptr) + it.label
			if it.detail != "" && gap > 1 {
				line += strings.Repeat(" ", gap) + lipgloss.NewStyle().Foreground(lipgloss.Color("255")).Render(it.detail)
			}
			line = ansi.Truncate(line, inner, "…")
		} else if it.detail != "" && gap > 1 {
			line = left + strings.Repeat(" ", gap) + dim.Render(it.detail)
		}
		body = append(body, line)
		rows++
	}
	more := ""
	if n := len(vis) - p.top - rows; n > 0 {
		more = fmt.Sprintf("%d more · ", n)
	}
	hint := "↑↓ move · enter select · esc close"
	if len(p.tabs) > 0 {
		hint = "tab/←→ switch · ↑↓ move · esc close"
	}
	body = append(body, "", dim.Render(more+hint))
	box := boxStyle.BorderForeground(accent).Width(w).Render(strings.Join(body, "\n"))
	return strings.Split(box, "\n")
}

// commandPicker lists every slash command; picking one runs it, or puts it
// in the composer when it needs an argument.
func commandPicker() *picker {
	all := allCommands()
	items := make([]pickItem, 0, len(all))
	for _, c := range all {
		label := "/" + c.name
		if c.args != "" {
			label += " " + c.args
		}
		items = append(items, pickItem{label: label, detail: c.desc, value: c.name})
	}
	items = append(items,
		pickItem{label: "Switch harness mode", detail: "karya · freehand · cli/codemode", value: ":harness"},
		pickItem{label: "Switch model", detail: "search every provider's models", value: ":models"},
		pickItem{label: "Cycle permission mode", detail: "shift+tab", value: ":mode"})
	return &picker{title: "Commands", items: items, onPick: func(m *Model, it pickItem) tea.Cmd {
		switch it.value {
		case ":harness":
			m.openHarnessPicker()
			return nil
		case ":models":
			m.openModels()
			return nil
		case ":mode":
			m.cycleMode()
			return nil
		}
		for _, c := range all {
			if c.name == it.value && (c.user || strings.HasPrefix(c.args, "<")) {
				m.comp.SetValue("/" + c.name + " ")
				m.comp.CursorEnd()
				return nil
			}
		}
		_, cmd := m.runSlash("/" + it.value)
		return cmd
	}}
}

// openModels opens the picker over every provider's models.
func (m *Model) openModels() { m.openModelsWith("", "") }

// openModelsWith opens the model picker. provider "" lists every provider;
// filter pre-fills the search line. The reload row keeps the same scope.
func (m *Model) openModelsWith(provider, filter string) { m.loadModels(provider, filter, false) }

// loadModels opens the model picker; refresh skips the week-long cache.
func (m *Model) loadModels(provider, filter string, refresh bool) {
	title := "Models"
	if provider != "" {
		title = "Models · " + provider
	}
	m.pick = &picker{title: title, loading: true, filter: filter, onPick: func(m *Model, it pickItem) tea.Cmd {
		if it.value == reloadModels { // re-ask the providers, skipping the week-long cache
			m.loadModels(provider, filter, true)
			return nil
		}
		m.tr.addUser("/model " + it.value)
		m.cfg.Send(wire.Query{Name: "model", Arg: it.value})
		return nil
	}}
	arg := provider
	if refresh {
		arg = strings.TrimSpace(provider + " refresh")
	}
	m.pickQuery = "models"
	m.cfg.Send(wire.Query{Name: "models", Arg: arg})
}

// currentProvider is the provider id of this session's model ("" before the
// server says).
func (m *Model) currentProvider() string {
	id, _, _ := strings.Cut(m.usage.Model, "/")
	if !strings.Contains(m.usage.Model, "/") {
		return ""
	}
	return id
}

// switchModel is /model: no arg picks among this provider's models; a bare
// name is a model of this provider; "provider/model" is taken as given.
func (m *Model) switchModel(arg string) {
	cur := m.currentProvider()
	if arg == "" {
		m.openModelsWith(cur, "")
		return
	}
	ref := arg
	if !strings.Contains(arg, "/") && cur != "" {
		ref = cur + "/" + arg
	}
	m.cfg.Send(wire.Query{Name: "model", Arg: ref})
}

// searchModels is /models: every provider's models, searchable; the arg
// starts the search.
func (m *Model) searchModels(arg string) { m.openModelsWith("", arg) }

// switchProvider is /provider: no arg opens the provider picker; an id
// switches to that provider's default model.
func (m *Model) switchProvider(arg string) {
	if arg != "" {
		m.pendingProvider = arg // no default model: its model list opens
		m.cfg.Send(wire.Query{Name: "model", Arg: arg})
		return
	}
	m.openProviders()
}

// openProviders opens the provider picker: a ready provider switches this
// session to its default model (or, without one, opens its models); one
// that is not ready goes to /connect; "+ add" explains a custom one.
func (m *Model) openProviders() {
	m.pick = &picker{title: "Providers", loading: true, onPick: func(m *Model, it pickItem) tea.Cmd {
		switch {
		case it.value == addProvider:
			m.tr.addNote("add a provider:  /connect <id> --url https://host/v1 [--header 'X-Org=acme'] [--model NAME[:ctx]] [--dotenv NAME | --env NAME]\n" +
				"saved to ~/.config/karya/providers.yaml; its models are listed live from the key")
			return nil
		case it.current: // ready
			m.tr.addUser("/provider " + it.value)
			m.pendingProvider = it.value
			m.cfg.Send(wire.Query{Name: "model", Arg: it.value})
			return nil
		default:
			m.tr.addUser("/connect " + it.value)
			return connect(m, it.value)
		}
	}}
	m.pickQuery = "providers"
	m.cfg.Send(wire.Query{Name: "providers"})
}

// addProvider is the provider picker's "add" row.
const addProvider = ":add"

// providerItems parses the /providers listing: "default …" then
// "✓ id  where" / "✗ id  where  why" rows. current = ready.
func providerItems(out string) []pickItem {
	items := []pickItem{{label: "+ Add a provider", detail: "custom URL, headers, models (providers.yaml)", value: addProvider}}
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		ready := strings.HasPrefix(t, "✓")
		if !ready && !strings.HasPrefix(t, "✗") {
			continue
		}
		f := strings.Fields(t)
		if len(f) < 2 {
			continue
		}
		status := "not ready"
		if ready {
			status = "ready"
		}
		detail := strings.Join(f[2:], " ")
		if detail != "" {
			detail = status + " · " + detail
		} else {
			detail = status
		}
		items = append(items, pickItem{label: f[1], detail: detail, value: f[1], current: ready})
	}
	return items
}

// reloadModels is the model picker's "reload" row.
const reloadModels = ":reload"

// modelItems parses the /models listing: "Title  (id, n models)" headers
// and "  provider/model [(default)] [▶]" rows.
func modelItems(out string) []pickItem {
	items := []pickItem{{label: "↻ Reload models", detail: "re-ask every provider (list is cached a week)", value: reloadModels}}
	group := ""
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "current ") {
			continue
		}
		if strings.HasSuffix(t, "models)") || strings.HasSuffix(t, "model)") {
			if i := strings.Index(t, "  ("); i > 0 {
				t = t[:i]
			}
			group = t
			continue
		}
		if strings.HasPrefix(t, "(") {
			continue
		}
		cur := strings.HasPrefix(t, "▶")
		t = strings.TrimSpace(strings.TrimPrefix(t, "▶"))
		var detail []string
		if a, rest, ok := strings.Cut(t, "  ["); ok { // the agent's own name for the model
			if name, b, ok := strings.Cut(rest, "]"); ok {
				detail, t = append(detail, name), a+" "+b
			}
		}
		f := strings.Fields(t)
		for _, x := range f[1:] {
			detail = append(detail, strings.Trim(x, "()"))
		}
		items = append(items, pickItem{label: f[0], detail: strings.Join(detail, " · "), group: group, value: f[0], current: cur})
	}
	return items
}
