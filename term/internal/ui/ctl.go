package ui

// The hooks `karya ctl` uses to see and steer a running UI. Every function
// here runs on the Bubble Tea goroutine, inside a CtlMsg, so it reads the
// same state the screen is drawn from. Actions are real key messages sent
// through the program, never direct state edits.

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

// CtlMsg runs Fn on the UI goroutine. The control socket sends it after the
// key messages of an action, so Fn also marks the point where they are done.
type CtlMsg struct{ Fn func(m *Model) tea.Cmd }

// CtlState is what `karya ctl read` reports besides the screen.
type CtlState struct {
	Mode          string     `json:"mode"` // "default", "plan", or "bypass"
	Model         string     `json:"model"`
	FellBackFrom  string     `json:"fell_back_from,omitempty"` // the model a fallback moved this session off
	Session       string     `json:"session"`
	SessionName   string     `json:"session_name"`
	Activity      string     `json:"activity,omitempty"` // streaming, thinking, or the running tool's name
	Running       []string   `json:"running,omitempty"`  // tools and sub-agents still running
	Queue         []string   `json:"queue"`              // prompts waiting behind the current turn
	ElapsedSec    int        `json:"elapsed_sec,omitempty"`
	Usage         CtlUsage   `json:"usage"`
	LastError     string     `json:"last_error,omitempty"`
	MCPUntrusted  string     `json:"mcp_untrusted,omitempty"` // project MCP servers held back until /mcp trust
	Busy          bool       `json:"busy"`
	State         string     `json:"state"` // idle | busy | asking
	Input         string     `json:"input"`
	Prompt        *CtlPrompt `json:"prompt,omitempty"`
	Menu          string     `json:"menu"`    // what is open: picker | slash | mention | prompt | agent | none
	Surface       CtlMenu    `json:"surface"` // the open surface with its title and items
	LastAssistant string     `json:"last_assistant"`
	Screen        string     `json:"screen"`
}

// CtlUsage is the token counts: the session's input and output, and the
// newest call's context against the model's window (0 = unknown).
type CtlUsage struct {
	Input   int `json:"input"`
	Output  int `json:"output"`
	Context int `json:"context,omitempty"`
	Window  int `json:"window,omitempty"`
	// Parts splits Context by cause (estimated), as /context shows it.
	Parts []wire.UsagePart `json:"parts,omitempty"`
}

// CtlPrompt is a pending permission prompt or question.
type CtlPrompt struct {
	Text     string   `json:"text"`
	Options  []string `json:"options"`
	Selected int      `json:"selected"`
}

// CtlMenu describes the open menu.
type CtlMenu struct {
	Kind     string   `json:"kind"` // picker | slash | mention | prompt | none
	Title    string   `json:"title,omitempty"`
	Items    []string `json:"items"`
	Selected int      `json:"selected"`
	Loading  bool     `json:"loading,omitempty"`
	Filter   string   `json:"filter,omitempty"` // picker: the typed search
	Tabs     []string `json:"tabs,omitempty"`   // picker: tabs (tab / shift+tab switch)
	Tab      int      `json:"tab,omitempty"`
}

// CtlCommand is one slash command.
type CtlCommand struct {
	Name string `json:"name"`
	Args string `json:"args,omitempty"`
	Desc string `json:"desc"`
	User bool   `json:"user,omitempty"` // a prompt command from the user's files
}

// CtlCommands lists the slash commands this UI accepts.
func (m *Model) CtlCommands() []CtlCommand {
	out := []CtlCommand{}
	for _, c := range matches("") {
		out = append(out, CtlCommand{Name: "/" + c.name, Args: c.args, Desc: c.desc, User: c.user})
	}
	return out
}

// CtlMessage is one transcript message.
type CtlMessage struct {
	Role string `json:"role"` // user | assistant
	Text string `json:"text"`
}

// CtlState snapshots the UI.
func (m *Model) CtlState() CtlState {
	s := CtlState{Mode: "default", Model: m.usage.Model, FellBackFrom: m.fellFrom, Session: m.session, SessionName: m.sessName, Queue: append([]string{}, m.ctlQueue...), LastError: m.ctlErr, MCPUntrusted: m.mcpUntrusted,
		Usage: CtlUsage{Input: m.usage.Input, Output: m.usage.Output, Context: m.usage.Context, Window: m.usage.Window, Parts: m.usage.Parts}, Busy: m.busy, State: m.ctlStateName(),
		Input: m.comp.Value(), Surface: m.CtlMenu(), Screen: ansi.Strip(m.ViewString())}
	s.Menu = s.Surface.Kind
	s.Mode = m.permMode()
	for _, b := range m.tr.blocks {
		if b.kind == "tool" && b.tool != nil && b.tool.result == nil {
			s.Running = append(s.Running, b.tool.call.Name)
		}
		if b.kind == "sub" && b.sub != nil && b.sub.running() {
			s.Running = append(s.Running, b.sub.kind)
		}
	}
	if m.busy {
		s.ElapsedSec = int(time.Since(m.started).Seconds())
		switch {
		case len(s.Running) > 0:
			s.Activity = s.Running[len(s.Running)-1]
		case m.tr.pend.Len() > 0:
			s.Activity = "streaming"
		default:
			s.Activity = "thinking"
		}
	}
	if !m.busy && s.State == "working" {
		s.Activity = "queued"
	}
	if m.ask != nil {
		p := &CtlPrompt{Text: m.ask.Prompt, Selected: m.choice, Options: []string{}}
		for _, o := range m.askOptions() {
			p.Options = append(p.Options, o.label)
		}
		s.Prompt = p
	}
	msgs := m.ctlSessionFrom(m.rewindFrom)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			s.LastAssistant = msgs[i].Text
			break
		}
	}
	return s
}

// ctlStateName is asking, working, error or idle. With prompts waiting
// behind the turn the UI is never idle.
func (m *Model) ctlStateName() string {
	switch {
	case m.ask != nil:
		return "asking"
	case m.busy:
		return "working"
	case m.ctlErr != "":
		return "error"
	case len(m.ctlQueue) > 0:
		return "working"
	}
	return "idle"
}

// CtlIdentity is the session id and name.
func (m *Model) CtlIdentity() (id, name string) { return m.session, m.sessName }

// ctlMet reports whether a `karya ctl wait` condition holds. The error says
// why it never will.
func (m *Model) ctlMet(cond string) (bool, error) {
	if sub, ok := strings.CutPrefix(cond, "text:"); ok {
		return strings.Contains(ansi.Strip(m.ViewString()), sub), nil
	}
	switch cond {
	case "idle", "working", "asking":
		st := m.ctlStateName()
		if st == "error" && cond != "working" {
			return false, fmt.Errorf("the turn failed: %s", m.ctlErr)
		}
		return st == cond, nil
	case "error":
		return m.ctlStateName() == cond, nil
	case "queue-empty":
		return len(m.ctlQueue) == 0, nil
	case "menu":
		mn := m.CtlMenu()
		return mn.Kind != "none" && !mn.Loading, nil
	}
	return false, fmt.Errorf("unknown condition %q", cond)
}

// CtlWatch is one waiting `karya ctl wait`.
type CtlWatch struct {
	cond string
	done chan error // gets nil once the condition holds, or why it never will
}

// CtlWatch calls for a value on the returned channel once cond holds. It is
// checked now and after every message, so nothing is missed in between.
func (m *Model) CtlWatch(cond string) (*CtlWatch, <-chan error) {
	w := &CtlWatch{cond: cond, done: make(chan error, 1)}
	m.ctlWatches = append(m.ctlWatches, w)
	m.ctlChanged()
	return w, w.done
}

// CtlUnwatch drops a watch that is no longer waited for.
func (m *Model) CtlUnwatch(w *CtlWatch) {
	m.ctlWatches = slices.DeleteFunc(m.ctlWatches, func(x *CtlWatch) bool { return x == w })
}

// ctlChanged runs after every message: it answers the watches whose
// condition now holds, and reports a new session id or name.
func (m *Model) ctlChanged() {
	m.ctlWatches = slices.DeleteFunc(m.ctlWatches, func(w *CtlWatch) bool {
		ok, err := m.ctlMet(w.cond)
		if ok || err != nil {
			w.done <- err
			return true
		}
		return false
	})
	if id := [2]string{m.session, m.sessName}; id != m.ctlIdentity {
		m.ctlIdentity = id
		if m.cfg.OnIdentity != nil {
			m.cfg.OnIdentity(m.session, m.sessName)
		}
	}
}

// CtlSession is the current transcript as user and assistant messages:
// consecutive text paragraphs join into one message.
func (m *Model) CtlSession() []CtlMessage { return m.ctlSessionFrom(0) }

func (m *Model) ctlSessionFrom(start int) []CtlMessage {
	if start < 0 {
		start = 0
	}
	if start > len(m.tr.blocks) {
		start = len(m.tr.blocks)
	}
	var out []CtlMessage
	add := func(role, text string) {
		if n := len(out); role == "assistant" && n > 0 && out[n-1].Role == "assistant" && !out[n-1].closed() {
			out[n-1].Text += text
			return
		}
		out = append(out, CtlMessage{Role: role, Text: text})
	}
	for _, b := range m.tr.blocks[start:] {
		switch b.kind {
		case "user":
			add("user", b.src)
		case "md":
			add("assistant", b.src)
		default:
			if n := len(out); n > 0 && out[n-1].Role == "assistant" && !out[n-1].closed() {
				out[n-1].Text += "\x00" // a tool row or note ends the message
			}
		}
	}
	if p := m.tr.pend.String(); strings.TrimSpace(p) != "" {
		add("assistant", p)
	}
	for i := range out {
		out[i].Text = strings.TrimSpace(strings.TrimSuffix(out[i].Text, "\x00"))
	}
	return out
}

func (c CtlMessage) closed() bool { return strings.HasSuffix(c.Text, "\x00") }

// CtlMenu describes what is open: any picker (models, providers, themes,
// commands, context, usage, sub-agents, ...: they share one type, so a new
// one is covered as it is), a sub-agent view, the permission or question
// prompt, the slash dropdown, the @file dropdown, or none.
func (m *Model) CtlMenu() CtlMenu {
	switch {
	case m.pick != nil:
		mn := CtlMenu{Kind: "picker", Title: m.pick.title, Selected: m.pick.cursor, Loading: m.pick.loading, Items: []string{},
			Filter: m.pick.filter, Tabs: m.pick.tabs, Tab: m.pick.tab}
		for _, it := range m.pick.visible() {
			mn.Items = append(mn.Items, it.label)
		}
		return mn
	case m.focus != nil: // a sub-agent full screen: esc goes back, arrows scroll
		return CtlMenu{Kind: "agent", Title: m.focus.kind + " " + m.focus.desc, Items: []string{}}
	case m.ask != nil:
		mn := CtlMenu{Kind: "prompt", Title: m.ask.Prompt, Selected: m.choice, Items: []string{}}
		for _, o := range m.askOptions() {
			mn.Items = append(mn.Items, o.label)
		}
		return mn
	}
	if hits := m.mentionHits(); len(hits) > 0 {
		mn := CtlMenu{Kind: "mention", Selected: min(m.sugAt, len(hits)-1), Items: []string{}}
		for _, f := range hits {
			mn.Items = append(mn.Items, "@"+f)
		}
		return mn
	}
	if m.MentionLoading() {
		return CtlMenu{Kind: "mention", Loading: true, Items: []string{}}
	}
	if p, ok := m.slashPrefix(); ok {
		if ms := matches(p); len(ms) > 0 {
			mn := CtlMenu{Kind: "slash", Selected: min(m.sugAt, len(ms)-1), Items: []string{}}
			for _, c := range ms {
				mn.Items = append(mn.Items, "/"+c.name)
			}
			return mn
		}
	}
	return CtlMenu{Kind: "none", Items: []string{}}
}

// CtlSelectKeys are the keys that choose target (an index, or an item's
// text: exact first, then a case-insensitive substring) in the open menu:
// arrows to it, then enter.
func (m *Model) CtlSelectKeys(target string) ([]string, error) {
	mn := m.CtlMenu()
	if mn.Kind == "none" || mn.Kind == "agent" {
		return nil, fmt.Errorf("no menu or prompt is open")
	}
	if mn.Kind == "prompt" && m.comp.Value() != "" {
		return nil, fmt.Errorf("the input box has text; enter would send it as the answer")
	}
	i, err := pickIndex(mn.Items, target)
	if err != nil {
		return nil, err
	}
	return arrowKeys(mn.Selected, i), nil
}

// CtlAnswerKeys are the keys that answer the pending prompt: allow (once or
// always) or deny.
func (m *Model) CtlAnswerKeys(allow, always bool) ([]string, error) {
	if m.ask == nil {
		return nil, fmt.Errorf("no permission prompt is pending")
	}
	if m.comp.Value() != "" {
		return nil, fmt.Errorf("the input box has text; enter would send it as the answer")
	}
	opts := m.askOptions()
	want := map[string]bool{"yes": true, "y": true, "allow": true, "allow_once": true, "allow once": true, "approve": true, "ok": true}
	switch {
	case always:
		want = map[string]bool{"always": true, "a": true, "allow_always": true, "allow always": true, "always allow": true}
	case !allow:
		want = map[string]bool{"no": true, "n": true, "deny": true, "reject": true, "reject_once": true, "reject once": true}
	}
	for i, o := range opts {
		if want[strings.ToLower(o.label)] || want[strings.ToLower(o.send)] {
			return arrowKeys(m.choice, i), nil
		}
	}
	labels := make([]string, len(opts))
	for i, o := range opts {
		labels[i] = o.label
	}
	return nil, fmt.Errorf("no matching option in %q", labels)
}

func pickIndex(items []string, target string) (int, error) {
	if n, err := strconv.Atoi(target); err == nil {
		if n < 0 || n >= len(items) {
			return 0, fmt.Errorf("index %d out of range (0..%d)", n, len(items)-1)
		}
		return n, nil
	}
	for i, it := range items {
		if it == target {
			return i, nil
		}
	}
	lt := strings.ToLower(target)
	for i, it := range items {
		if strings.Contains(strings.ToLower(it), lt) {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no item matches %q", target)
}

func arrowKeys(from, to int) []string {
	var keys []string
	for ; from < to; from++ {
		keys = append(keys, "down")
	}
	for ; from > to; from-- {
		keys = append(keys, "up")
	}
	return append(keys, "enter")
}

var ctlKeys = map[string]rune{
	"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "backspace": tea.KeyBackspace,
	"delete": tea.KeyDelete, "up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
	"home": tea.KeyHome, "end": tea.KeyEnd, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "space": tea.KeySpace,
	"insert": tea.KeyInsert,
}

// ParseKey turns a key name ("enter", "shift+tab", "ctrl+c", "a") into the
// key message a terminal would deliver.
func ParseKey(name string) (tea.KeyPressMsg, error) {
	aliases := map[string]string{"escape": "esc", "return": "enter", "pageup": "pgup", "pagedown": "pgdown", "del": "delete"}
	parts := strings.Split(name, "+")
	base := parts[len(parts)-1]
	if a, ok := aliases[strings.ToLower(base)]; ok {
		base = a
	}
	var k tea.KeyPressMsg
	for _, mod := range parts[:len(parts)-1] {
		switch strings.ToLower(mod) {
		case "ctrl":
			k.Mod |= tea.ModCtrl
		case "shift":
			k.Mod |= tea.ModShift
		case "alt":
			k.Mod |= tea.ModAlt
		default:
			return k, fmt.Errorf("unknown modifier %q in %q", mod, name)
		}
	}
	if r, ok := ctlKeys[strings.ToLower(base)]; ok {
		k.Code = r
		if r == tea.KeySpace && k.Mod == 0 {
			k.Text = " "
		}
		return k, nil
	}
	if utf8.RuneCountInString(base) != 1 {
		return k, fmt.Errorf("unknown key %q", name)
	}
	r, _ := utf8.DecodeRuneInString(base)
	k.Code = r
	if k.Mod == 0 || k.Mod == tea.ModShift {
		k.Text = base
		k.Mod = 0
	}
	return k, nil
}

// TypeKeys are the key messages for typing s; a newline is shift+enter (a
// new line in the input, not a submit).
func TypeKeys(s string) []tea.KeyPressMsg {
	var out []tea.KeyPressMsg
	for _, r := range s {
		switch r {
		case '\n':
			out = append(out, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
		case '\r':
		case ' ':
			out = append(out, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		default:
			out = append(out, tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
	return out
}
