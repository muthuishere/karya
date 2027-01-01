package ui

import (
	"charm.land/lipgloss/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

// command is one slash command. query names a server query; otherwise run
// handles it in the terminal. user marks a prompt command from the server
// (usercmds.go): it is submitted as typed and the server expands it.
type command struct {
	name, args, desc string
	query            string
	run              func(m *Model, arg string) tea.Cmd
	user             bool
}

// commands is the slash command table.
var commands []command

func init() {
	commands = append([]command{{name: "help", desc: "list commands", run: func(m *Model, _ string) tea.Cmd { m.tr.addOut(helpText()); return nil }}}, baseCommands...)
}

var baseCommands = []command{
	{name: "clear", args: "[skip]", desc: "write .karya/HANDOVER.md, then start a new session (skip: no note)", run: func(m *Model, arg string) tea.Cmd {
		if m.session == "" || strings.TrimSpace(arg) == "skip" {
			m.clear()
			return nil
		}
		m.clearPending = true
		m.tr.addNote("writing .karya/HANDOVER.md for the next session…")
		m.cfg.Send(wire.Query{Name: "handover"})
		return nil
	}},
	{name: "handover", args: "[note]", desc: "write .karya/HANDOVER.md so a fresh session can continue (session stays)", query: "handover"},
	{name: "resume", args: "<id>", desc: "switch to a stored session (see /sessions)", run: func(m *Model, arg string) tea.Cmd {
		if arg == "" {
			m.cfg.Send(wire.Query{Name: "sessions"})
			return nil
		}
		m.switchSession(arg, "resumed "+arg)
		return nil
	}},
	{name: "resume-global", desc: "this folder's sessions across Karya and other agents (crossmem)", run: func(m *Model, arg string) tea.Cmd {
		return m.openGlobalResume()
	}},
	{name: "sessions", desc: "stored sessions, newest first", query: "sessions"},
	{name: "memory", args: "[pause|resume|off|on|lint]", desc: "auto-memory: its folders and state; pause/resume this session; off/on", query: "memory"},
	{name: "dream", args: "[store]", desc: "consolidate a memory store now (one model call)", query: "dream"},
	{name: "context", desc: "what fills the context window: usage bar, skills, MCP, tools", run: func(m *Model, _ string) tea.Cmd { m.openContext(0); return nil }},
	{name: "name", args: "<name>", desc: "name this session (tab title, header, /sessions)", run: func(m *Model, arg string) tea.Cmd {
		if arg == "" {
			m.tr.addOut("session name: " + map[bool]string{true: "(none yet)", false: m.sessName}[m.sessName == ""])
			return nil
		}
		m.setName(arg)
		m.tr.addNote("session named: " + m.sessName)
		return nil
	}},
	{name: "theme", desc: "colours: karya, claude, opencode, grok… (live preview)", run: func(m *Model, _ string) tea.Cmd { m.openThemes(); return nil }},
	{name: "usage", args: "[today|week|month|all] [folder|all]", desc: "usage analytics: tokens, cache, cost, turns, tools, models", run: func(m *Model, arg string) tea.Cmd { m.openUsage(arg); return nil }},
	{name: "skills", desc: "agent skills available to this session", run: func(m *Model, _ string) tea.Cmd { m.openContext(1); return nil }},
	{name: "mcp", args: "[list|trust]", desc: "MCP servers and their status; list: what each runs; trust: start this folder's project servers", run: func(m *Model, arg string) tea.Cmd {
		if a := strings.TrimSpace(arg); a != "" {
			m.cfg.Send(wire.Query{Name: "mcp", Arg: a})
			return nil
		}
		m.openContext(2)
		return nil
	}},
	{name: "tools", desc: "every tool, its source, tier and size", run: func(m *Model, _ string) tea.Cmd { m.openContext(3); return nil }},
	{name: "watches", desc: "this session's listeners", query: "watches"},
	{name: "agents", desc: "Karya servers on this machine", query: "agents"},
	{name: "threads", desc: "list and switch to persistent child threads in this session", run: func(m *Model, _ string) tea.Cmd {
		m.askThreads()
		m.openSubPicker()
		return nil
	}},
	{name: "tell", args: "<agent> <message>", desc: "message a thread or a running sub-agent; it reads it before its next model call (ids: ctrl+a)", run: func(m *Model, arg string) tea.Cmd {
		agent, text, _ := strings.Cut(arg, " ")
		if text = strings.TrimSpace(text); text == "" {
			m.tr.addNote("usage: /tell <agent> <message>  (thread id or name, or a sub-agent's id; ctrl+a lists them, m writes to the open one)")
			return nil
		}
		m.tell(agent, text)
		return nil
	}},
	{name: "provider", args: "[id]", desc: "switch provider (its default model); not set up yet: add its key", run: func(m *Model, arg string) tea.Cmd { m.switchProvider(arg); return nil }},
	{name: "model", args: "[model]", desc: "switch model within this provider", run: func(m *Model, arg string) tea.Cmd { m.switchModel(arg); return nil }},
	{name: "models", args: "[search]", desc: "search every provider's models and switch", run: func(m *Model, arg string) tea.Cmd { m.searchModels(arg); return nil }},
	{name: "think", args: "[off|low|medium|high|adaptive|reset]", desc: "set session thinking/reasoning level for the next message", query: "think"},
	{name: "plan", args: "[off|<provider/model>]", desc: "enter/exit read-only Plan Mode (optionally with a planning model)", query: "plan"},
	{name: "coordinator", args: "[on|off|status]", desc: "multi-agent Coordinator Mode: the main thread plans and delegates, threads do the work", query: "coordinator"},
	{name: "compact", args: "[what to keep]", desc: "summarize the older messages now so the context is smaller (the session log keeps everything)", query: "compact"},
	{name: "rewind", args: "[n]", desc: "undo the last n prompts (default 1) when the history is poisoned; the prompt returns to the composer. Files changed by the edit tools are put back; bash changes are not", query: "rewind"},
	{name: "export", args: "[path]", desc: "write this session as Markdown (default karya-session-<short id>.md in the folder)", query: "export"},
	{name: "retry", desc: "after a rate limit: retry now instead of waiting for the reset", query: "retry"},
	{name: "reload", desc: "re-read provider config (~/.config/karya/providers.yaml, ~/.karya/karya.json)", query: "reload"},
	{name: "extensions", desc: "extension folders (~/.karya/extensions, .karya/extensions) and what each adds", query: "extensions"},
	{name: "hooks", args: "[trust|reload]", desc: "lifecycle hooks loaded and left out; trust this folder's hooks", query: "hooks"},
	{name: "codemode", args: "[on|off|reset]", desc: "Code Mode status, or switch it for this session (model drives tools from scripts)", query: "codemode"},
	{name: "mode", args: "[karya|freehand|cli|codemode|reset]", desc: "Switch harness mode (Karya, Freehand, or CLI/CodeMode)", run: func(m *Model, arg string) tea.Cmd {
		if strings.TrimSpace(arg) == "" {
			m.openHarnessPicker()
			return nil
		}
		m.cfg.Send(wire.Query{Name: "harness", Arg: strings.TrimSpace(arg)})
		return nil
	}},
	{name: "harness", args: "[karya|freehand|cli|codemode|reset]", desc: "ToolNexus harness style status, or switch (karya/standard, freehand, cli/codemode)", run: func(m *Model, arg string) tea.Cmd {
		if strings.TrimSpace(arg) == "" {
			m.openHarnessPicker()
			return nil
		}
		m.cfg.Send(wire.Query{Name: "harness", Arg: strings.TrimSpace(arg)})
		return nil
	}},
	{name: "huddle", args: "<question>", desc: "discuss a decision with a room of expert personas", run: func(m *Model, arg string) tea.Cmd {
		if strings.TrimSpace(arg) == "" {
			m.tr.addNote("usage: /huddle <question>  (see /personas)")
			return nil
		}
		text := "Use the huddle tool to discuss this, then tell me the decision and why: " + arg
		m.turn++
		m.tr.addUser("/huddle " + arg)
		m.cfg.Send(wire.Submit{Text: text, Bypass: m.bypass, Mode: m.permMode()}) // a prompt: the session's permission mode
		was := m.busy
		m.busy = true
		return m.startSpin(was)
	}},
	{name: "personas", args: "[search]", desc: "huddle personas you can seat", query: "personas"},
	{name: "connect", args: "<provider>", desc: "add a provider key (stored in the sec vault)", run: connect},
	{name: "quit", desc: "detach and exit (turns keep running)"},
}

// aliases are old or plural spellings kept working.
var aliases = map[string]string{"providers": "provider"}

// clear starts a new session: the next message begins it. The handover
// note, if /clear wrote one, reaches it through the system prompt.
func (m *Model) clear() {
	m.clearPending = false
	if m.session != "" {
		m.cfg.Send(wire.Query{Name: "session_end"}) // the server stops the old session's scripts
	}
	m.cfg.Send(wire.NewSession{})
	m.tr.reset()
	m.todos, m.ask, m.busy, m.session = nil, nil, false, ""
	m.ctlQueue, m.ctlErr = nil, ""
	m.thinkLevel = ""
	if m.permMode() == "plan" {
		m.setPermMode("default")
	}
	m.resetCounts()
	m.tr.addNote("new session: the next message starts it")
}

// resetCounts starts the footer's per-session numbers over: context,
// turns, tool calls and the time they were counted over. The model and its
// window stay.
func (m *Model) resetCounts() {
	m.usage = wire.Usage{Model: m.usage.Model, Window: m.usage.Window}
	m.fellFrom = "" // a new session starts on the user's pick again
	m.rewindFrom = 0
	m.turn, m.toolRuns, m.toolUse, m.since = 0, 0, map[string]int{}, time.Now()
}

func helpText() string {
	var b strings.Builder
	for i, c := range allCommands() {
		if i > 0 {
			b.WriteByte('\n')
		}
		name := "/" + c.name
		if c.args != "" {
			name += " " + c.args
		}
		b.WriteString(name + strings.Repeat(" ", max(1, 16-len(name))) + c.desc)
	}
	return b.String()
}

// matches lists commands whose name starts with prefix (no slash), sorted.
func matches(prefix string) []command {
	var out []command
	for _, c := range allCommands() {
		if strings.HasPrefix(c.name, prefix) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// slashPrefix is the command word being typed ("/to" -> "to"), and whether
// the composer holds a command still being named (no space yet).
func (m *Model) slashPrefix() (string, bool) {
	v := m.comp.Value()
	if !strings.HasPrefix(v, "/") || strings.ContainsAny(v, " \n") {
		return "", false
	}
	return v[1:], true
}

const maxSuggest = 8

// sugRow is one dropdown row: the name that is picked and the dim text after it.
type sugRow struct{ name, rest string }

// suggestRows is the dropdown above the composer: the files matching an
// @mention being typed (mention.go), or every matching slash command with
// its arguments and description; the highlighted one is what tab / enter /
// a click picks. Empty when neither is being typed.
func (m *Model) suggestRows() []string {
	if hits := m.mentionHits(); len(hits) > 0 {
		rows := make([]sugRow, len(hits))
		for i, f := range hits {
			rows[i] = sugRow{name: "@" + f}
		}
		return m.dropdown(rows, "enter insert")
	}
	if m.MentionLoading() && m.at.slow {
		return []string{dim.Render(ansi.Truncate("  listing files…", m.w, "…"))}
	}
	p, ok := m.slashPrefix()
	if !ok || m.ask != nil || m.pick != nil {
		return nil
	}
	ms := matches(p)
	if len(ms) == 0 {
		return []string{dim.Render(ansi.Truncate("  no command /"+p+"  (ctrl+p lists all)", m.w, "…"))}
	}
	rows := make([]sugRow, len(ms))
	for i, c := range ms {
		name := "/" + c.name
		if c.args != "" {
			name += " " + c.args
		}
		rows[i] = sugRow{name, strings.Repeat(" ", max(2, 30-len(name))) + "— " + c.desc}
	}
	return m.dropdown(rows, "enter run")
}

// dropdown renders rows with the one at sugAt highlighted, maxSuggest at a time.
func (m *Model) dropdown(rows []sugRow, enter string) []string {
	if m.sugAt >= len(rows) {
		m.sugAt = len(rows) - 1
	}
	top := max(0, m.sugAt-maxSuggest+1)
	var out []string
	for i := top; i < len(rows) && i < top+maxSuggest; i++ {
		name := rows[i].name
		line := ansi.Truncate(name+rows[i].rest, m.w-4, "…")
		if i == m.sugAt {
			pad := strings.Repeat(" ", max(0, m.w-4-ansi.StringWidth(line)))
			out = append(out, lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(accent).Render("  "+line+pad))
		} else if rest, ok := strings.CutPrefix(line, name); ok {
			out = append(out, "  "+lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Render(name)+dim.Render(rest))
		} else { // narrow: the cut went into the name itself
			out = append(out, "  "+lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Render(line))
		}
	}
	if len(rows) > maxSuggest {
		out = append(out, dim.Render(ansi.Truncate(fmt.Sprintf("  %d of %d · ↑↓ choose · tab complete · %s", m.sugAt+1, len(rows), enter), m.w, "…")))
	}
	return out
}

// menuLen is how many rows the open dropdown has (0: none is open).
func (m *Model) menuLen() int {
	if n := len(m.mentionHits()); n > 0 {
		return n
	}
	if p, ok := m.slashPrefix(); ok && m.ask == nil {
		return len(matches(p))
	}
	return 0
}

// suggestLine keeps the old single-line form for callers/tests.
func (m *Model) suggestLine() string { return strings.Join(m.suggestRows(), "\n") }

// complete fills in the highlighted file or command on tab.
func (m *Model) complete() bool {
	if m.completeMention() {
		return true
	}
	p, ok := m.slashPrefix()
	if !ok {
		return false
	}
	if ms := matches(p); len(ms) > 0 {
		m.comp.SetValue("/" + ms[min(m.sugAt, len(ms)-1)].name + " ")
		m.comp.CursorEnd()
		m.sugAt = 0
		return true
	}
	return false
}

// runSlash handles a submitted "/cmd arg" line. It reports false for text
// that is not a command, so it goes to the model as a prompt ("//x" escapes).
func (m *Model) runSlash(text string) (bool, tea.Cmd) {
	if !strings.HasPrefix(text, "/") || strings.HasPrefix(text, "//") {
		return false, nil
	}
	name, arg, _ := strings.Cut(text[1:], " ")
	arg = strings.TrimSpace(arg)
	if alias, ok := aliases[name]; ok {
		name = alias
	}
	var c *command
	all := allCommands()
	for i := range all {
		if all[i].name == name {
			c = &all[i]
		}
	}
	if c != nil && c.user {
		return false, nil // a prompt command: submitted as typed, expanded by the server
	}
	if c == nil {
		if ms := matches(name); len(ms) == 1 && name != "" && ms[0].user {
			m.tr.addErr("unknown command /" + name + "  (did you mean /" + ms[0].name + "?)")
			return true, nil
		} else if len(ms) == 1 && name != "" {
			c = &ms[0]
		} else {
			m.tr.addErr("unknown command /" + name + "  (/help lists them)")
			return true, nil
		}
	}
	panel := map[string]bool{"theme": true, "usage": true, "context": true, "skills": true, "mcp": true, "tools": true, "models": true}[c.name] || ((c.name == "provider" || c.name == "model") && arg == "")
	if !panel {
		m.tr.addUser("/" + c.name + strings.TrimRight(" "+arg, " "))
	}
	m.tr.offset = 0
	arg = m.pastes.expand(arg) // the transcript shows the tokens; the command gets what they stand for
	switch {
	case c.name == "quit":
		return true, tea.Quit
	case c.query != "":
		m.cfg.Send(wire.Query{Name: c.query, Arg: arg})
		return true, nil
	default:
		return true, c.run(m, arg)
	}
}

// connectDone reports karya-connect finished.
type connectDone struct{ err error }

// ConnectArgs go before the user's arguments (the single binary sets
// ConnectBin to itself and ConnectArgs to ["connect"]).
var ConnectArgs []string

// ConnectBin finds karya-connect: $KARYA_CONNECT, next to this binary, or PATH.
var ConnectBin = func() string {
	if p := os.Getenv("KARYA_CONNECT"); p != "" {
		return p
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "karya-connect")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "karya-connect"
}

// connect suspends the screen and runs karya-connect: the key is typed
// there, with no echo, and never passes through the terminal or the wire.
func connect(m *Model, arg string) tea.Cmd {
	args := strings.Fields(arg)
	c := exec.Command(ConnectBin(), append(append([]string{}, ConnectArgs...), args...)...)
	c.Env = append(os.Environ(), "KARYA_CONNECT_PAUSE=1")
	return tea.ExecProcess(c, func(err error) tea.Msg { return connectDone{err} })
}
