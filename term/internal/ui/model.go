// Package ui is the one screen: transcript, tool rows, patch blocks,
// composer, ask line, todo strip, status bar.
package ui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

// InMsg delivers a server message into the Bubble Tea loop.
type InMsg struct{ In wire.In }

// InBatch delivers several server messages in one update (the reader
// coalesces bursts so a fast stream costs one frame, not one per delta).
type InBatch []wire.In

// Config is static status information.
type Config struct {
	Model string
	// SwitchModel is a model asked for with --model: the UI switches to it
	// at startup. Empty leaves the folder's model alone.
	SwitchModel string
	Folder      string
	MCP         int
	Dir         string // full folder path, for the footer
	// Bypass starts the session in bypass permission mode (shift+tab toggles).
	Bypass bool
	// Send receives every outbound wire message (submit / answer / cancel).
	Send func(wire.Out)
	// OnState, if set, hears state changes: "working", "blocked" (with the
	// question) or "idle", and the session id once known. Used for Herdr.
	OnState func(state, session, message string)
	// OnIdentity, if set, hears the session id and name when either changes.
	OnIdentity func(session, name string)
	// UX: names, keybindings, status line (sessionux.go).
	UX UX
	// ResumeGlobal opens the cross-agent resume picker at start (--resume-global).
	ResumeGlobal bool
	// Prompt is submitted once at start (karya continue "<prompt>").
	// AwaitHistory: a session was attached, so Prompt goes after its history.
	Prompt       string
	AwaitHistory bool
	// Worktree is set when the session runs in a --worktree worktree. The
	// footer shows it; a status-line payload exposes Path as
	// workspace.git_worktree and Name as worktree.name.
	Worktree *WorktreeInfo
}

// WorktreeInfo describes a --worktree session's worktree.
type WorktreeInfo struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Branch string `json:"branch,omitempty"`
}

type Model struct {
	promptDue, promptSent bool // Config.Prompt (history.go)

	cfg             Config
	w, h            int
	tr              *transcript
	comp            textarea.Model
	ask             *wire.Ask
	todos           []wire.TodoItem
	usage           wire.Usage
	turn            int
	busy            bool
	hist            []string
	histAt          int
	draft           string // what was typed before up recalled a prompt; down brings it back
	sendOnPaste     bool   // enter was pressed while a paste was still being read
	pastes          pastes // tokens in the input for pasted images and long text
	session         string // current session id, once the server named it
	bypass          bool
	mode            string  // "default", "plan", or "bypass"
	planQuiet       int     // quiet plan queries in flight (from shift+tab)
	thinkLevel      string  // session thinking level from /think ("off", "low", "medium", "high", "adaptive")
	pick            *picker // open popup list, owns the keys
	pickQuery       string  // the query whose result fills pick
	cancelling      bool
	outer           int            // terminal width; m.w is it minus the side margins
	toolUse         map[string]int // tools run this session, by name
	toolRuns        int
	since           time.Time
	invSkills       int
	invMCP          int
	invTools        int
	sessName        string  // the session's name: /name, else from the first prompt
	stats           *stats  // session analytics (/usage)
	rewindFrom      int     // transcript block index after last /rewind; older blocks don't count for LastAssistant
	ticking         bool    // a tick chain is running
	fellFrom        string  // the model this session was moved off by a fallback ("" = never)
	quietModel      bool    // the startup model query: update the info line, print nothing
	cmState         string  // "on" | "off" | "" (unknown): Code Mode for this session, for the footer
	cmQuiet         int     // footer codemode queries in flight: their replies print nothing
	hrQuiet         int     // quiet harness queries in flight
	harnessMode     string  // "standard" (karya), "freehand", "codemode"
	pendingProvider string  // /provider picked this id: no default model opens its models
	sugAt           int     // highlighted row of the slash / @file dropdown
	at              mention // @file completion (mention.go)
	atSeq           int     // numbers the @file listings, so a late one is ignored
	selFrom         int     // mouse selection: first and last screen row, -1 = none
	selTo           int
	selFromX        int // columns of the first and last cell
	selToX          int
	selDrag         bool
	copied          time.Time // last copy, for the footer toast
	// clearPending: /clear is waiting for the handover note before it clears.
	clearPending  bool
	screen        []string    // last rendered screen, for selection and clicks
	stripTop      int         // screen row of the agent strip's first row (-1 = none)
	sugTop        int         // screen row of the first dropdown row (-1 = none)
	focus         *subAgent   // sub-agent shown full screen (nil = main transcript)
	focusTr       *transcript // its rendered view
	threads       []uiThread  // persistent child threads in this session
	focusThread   *uiThread   // focused persistent thread (nil = coordinator)
	focusThreadTr *transcript // rendered transcript for the focused persistent thread
	threadNotes   []string    // notes in it about the user's last message; its history does not have them
	threadQuiet   int         // quiet thread_op queries in flight
	tellPending   int         // messages to agents whose outcome has not come back
	choice        int         // highlighted option in the ask popup
	started       time.Time
	frame         int
	ux            uxState       // session UX (sessionux.go)
	importName    string        // the name the session being imported will get (resumeglobal.go)
	gres          *globalResume // /resume-global's picker until both lists load (resumeglobal.go)
	ctlQueue      []string      // prompts the server queued behind the turn (ctl status)
	ctlErr        string        // the last turn's failure, until the next turn (ctl status)
	ctlWatches    []*CtlWatch   // ctl wait requests still waiting
	ctlIdentity   [2]string     // the session id and name OnIdentity last heard
	mcpUntrusted  string        // the server's note on project MCP servers held back until /mcp trust (ctl status)
	pickTop       int           // the picker's first screen row, as last drawn (cursor.go)
	compTop       int           // the input panel's first screen row, as last drawn
	widths        ansi.Method   // how Bubble Tea counts cells on this terminal
}

const maxComposerLines = 8

type tickMsg struct{}

func tick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

var (
	accent      = lipgloss.Color("#D97757")
	borderColor = lipgloss.Color("240")
	boxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(borderColor).Padding(0, 1)
	spinFrames  = []string{"·", "✢", "✳", "✶", "✻", "✽", "✻", "✶", "✳", "✢"}
)

func New(cfg Config) *Model {
	if cfg.Send == nil {
		cfg.Send = func(wire.Out) {}
	}
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.Prompt = "› "
	ta.Placeholder = "Ask anything, or / for commands"
	ta.CharLimit = 0
	ta.DynamicHeight = true
	ta.MinHeight = 1
	ta.MaxHeight = maxComposerLines
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	ta.SetStyles(composerStyles())
	ta.SetHeight(1)
	ta.SetVirtualCursor(false) // the terminal's own cursor instead (cursor.go)
	ta.Focus()
	initMode := "default"
	if cfg.Bypass {
		initMode = "bypass"
	}
	m := &Model{cfg: cfg, comp: ta, w: 76, outer: 80, h: 24, bypass: cfg.Bypass, mode: initMode, toolUse: map[string]int{}, since: time.Now(), invSkills: -1, selFrom: -1, stats: newStats()}
	m.tr = newTranscript(80)
	m.usage.Model = cfg.Model
	m.layout()
	m.initUX()
	return m
}

// composerStyles are the input's styles in the current theme.
func composerStyles() textarea.Styles {
	st := textarea.DefaultStyles(true)
	for _, ss := range []*textarea.StyleState{&st.Focused, &st.Blurred} {
		ss.CursorLine = lipgloss.NewStyle().Background(panelBg)
		ss.Base = lipgloss.NewStyle().Background(panelBg)
		ss.Text = lipgloss.NewStyle().Background(panelBg)
		ss.EndOfBuffer = lipgloss.NewStyle().Background(panelBg)
		ss.Prompt = lipgloss.NewStyle().Foreground(accent).Background(panelBg).Bold(true)
		ss.Placeholder = lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Background(panelBg)
	}
	return st
}

func (m *Model) Init() tea.Cmd {
	m.cfg.Send(wire.Query{Name: "inventory"})     // skills / MCP / tools counts for the footer
	m.cfg.Send(wire.Query{Name: "mcp_untrusted"}) // project MCP servers held back until trusted
	m.askCodeMode()                               // Code Mode on/off for the footer
	m.askHarness()                                // active harness mode for banner/composer
	m.refreshUserCommands()                       // prompt commands for the slash menu (usercmds.go)
	if m.cfg.SwitchModel != "" {
		m.cfg.Send(wire.Query{Name: "model", Arg: m.cfg.SwitchModel}) // --model: the answer is shown and sets the info line
	} else {
		m.quietModel = true
		m.cfg.Send(wire.Query{Name: "model"}) // the real model name for the info line
	}
	if m.cfg.ResumeGlobal {
		return tea.Batch(waitImage, m.openGlobalResume())
	}
	if m.cfg.Prompt != "" && !m.cfg.AwaitHistory {
		return tea.Batch(waitImage, func() tea.Msg { return initialPromptMsg{} })
	}
	return waitImage
}

type imageReadyMsg struct{}

// waitImage turns a finished remote image fetch into a redraw.
func waitImage() tea.Msg { <-ImageReady; return imageReadyMsg{} }

func (m *Model) layout() {
	// A short window gets a short input: the panel's other rows need 7 lines,
	// and one more for the conversation, so a tall paste scrolls inside the
	// input instead of pushing the whole panel off the screen.
	m.comp.MaxHeight = max(1, min(maxComposerLines, m.h-8))
	m.comp.SetWidth(max(m.w-4, 10)) // the panel's left bar and its padding
	m.tr.setWidth(m.w)
}

func (m *Model) transcriptHeight() int {
	h := m.h - 1 - (m.comp.Height() + 5) // panel: pad, input, blank, info, pad; plus the gap above it
	h -= len(m.agentRows())
	if m.busy {
		h--
	}
	if len(m.todos) > 0 {
		h--
	}
	if m.ask != nil {
		h -= len(m.askBox())
	}
	h -= len(m.suggestRows())
	if m.pick != nil {
		h -= len(m.pick.view(m.w))
	}
	if h < 1 {
		h = 1
	}
	return h
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	defer m.ctlChanged()
	if c, ok := msg.(CtlMsg); ok { // karya ctl (ctl.go)
		return m, c.Fn(m)
	}
	if g, ok := msg.(globalListMsg); ok { // /resume-global's crossmem list (resumeglobal.go)
		m.gotGlobalRows(g)
		return m, nil
	}
	if r, ok := msg.(tea.ModeReportMsg); ok {
		m.gotMode(r)
	}
	msg, uxCmd, handled := m.preUpdate(msg)
	if handled {
		return m, uxCmd
	}
	prev := m.session
	mm, cmd := m.update(msg)
	post := m.postUpdate(prev) // the session's saved name is claimed before a prompt goes
	promptCmd := m.sendInitialPrompt()
	m.reportState()
	return mm, tea.Batch(cmd, uxCmd, post, promptCmd, m.listMentions())
}

// reportState tells OnState the current state; the receiver skips repeats.
func (m *Model) reportState() {
	if m.cfg.OnState == nil {
		return
	}
	switch {
	case m.ask != nil:
		m.cfg.OnState("blocked", m.session, m.ask.Prompt)
	case m.busy:
		m.cfg.OnState("working", m.session, "")
	default:
		m.cfg.OnState("idle", m.session, "")
	}
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case initialPromptMsg:
		m.promptDue = true
		return m, nil
	case tea.WindowSizeMsg:
		m.outer, m.h = msg.Width, msg.Height
		m.w = max(20, msg.Width-margin*2)
		m.layout()
		return m, nil
	case pastedPathMsg:
		return m, m.pasteLanded(msg)
	case mentionFilesMsg:
		m.gotMentionFiles(msg)
		return m, nil
	case mentionSlowMsg:
		m.at.slow = m.at.slow || msg.id == m.at.id
		return m, nil
	case InMsg:
		was := m.busy
		m.handleIn(msg.In)
		m.refreshFocus()
		return m, m.startSpin(was)
	case InBatch:
		was := m.busy
		for _, in := range msg {
			m.handleIn(in)
		}
		m.refreshFocus()
		return m, m.startSpin(was)
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		if m.clickDropdown(msg.Y) || m.clickStrip(msg.Y) {
			return m, nil
		}
		m.selFrom, m.selTo, m.selDrag = msg.Y, msg.Y, true
		m.selFromX, m.selToX = msg.X, msg.X
		return m, nil
	case tea.MouseMotionMsg:
		if m.selDrag {
			m.selTo, m.selToX = msg.Y, msg.X
		}
		return m, nil
	case tea.MouseReleaseMsg:
		if !m.selDrag {
			return m, nil
		}
		m.selDrag = false
		m.selTo, m.selToX = msg.Y, msg.X
		if m.selFrom == m.selTo && m.selFromX == m.selToX { // a click: open a sub-agent row, else clear
			y := m.selFrom
			m.selFrom = -1
			if m.pick == nil && m.focus == nil && y < len(m.tr.viewBlock) {
				if bi := m.tr.viewBlock[y]; bi >= 0 && bi < len(m.tr.blocks) && m.tr.blocks[bi].sub != nil {
					m.openSub(m.tr.blocks[bi].sub)
				}
			}
			return m, nil
		}
		text := m.selection()
		if strings.TrimSpace(text) == "" {
			return m, nil
		}
		m.copied = time.Now()
		// OSC52 reaches the clipboard through ssh/tmux where the terminal
		// allows it; the OS tool covers terminals that ignore OSC52
		// (Terminal.app, many tmux setups).
		return m, tea.Batch(tea.SetClipboard(text), copyNative(text))
	case tickMsg:
		if !m.busy && !m.tr.anyRunning() {
			m.ticking = false
			return m, nil
		}
		m.frame++
		if m.frame%8 == 0 { // ~1 s: running sub-agents' elapsed time
			m.tr.tickSubs()
			m.refreshFocus()
		}
		return m, tick()
	case imageReadyMsg:
		m.tr.rerenderImages()
		return m, waitImage
	case tea.MouseWheelMsg:
		tr := m.tr
		if m.focus != nil {
			tr = m.focusTr
		}
		if msg.Button == tea.MouseWheelUp {
			tr.scroll(3, m.transcriptHeight())
		} else {
			tr.scroll(-3, m.transcriptHeight())
		}
		return m, nil
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	case connectDone:
		if msg.err != nil {
			m.tr.addErr("connect: " + msg.err.Error())
		}
		m.cfg.Send(wire.Query{Name: "reload"}) // the server picks up the new key
		return m, resetCursorShape
	}
	if pm, ok := msg.(tea.PasteMsg); ok {
		c := normalizePaste(pm.Content)
		if m.ask == nil { // an answer to a question is sent as typed
			if p, ok := droppedImage(c); ok {
				c = m.spaced(m.pastes.image(p)) + " "
			} else {
				c = m.pastes.text(c)
			}
		}
		m.comp.InsertString(c)
		return m, nil
	}
	var cmd tea.Cmd
	m.comp, cmd = m.comp.Update(msg)
	return m, cmd
}

// submitText sends what was typed as a prompt and draws it.
func (m *Model) submitText(text string) tea.Cmd {
	sent := text // "//x" goes as typed: the server strips the escape and never expands it
	if strings.HasPrefix(text, "//") {
		text = text[1:]
	}
	m.hist = append(m.hist, sent) // as typed: a recalled "//x" stays a prompt
	m.histAt = len(m.hist)
	m.turn++
	m.tr.addUser(text) // as typed: the tokens, not the pasted bulk
	m.tr.offset = 0
	m.cfg.Send(wire.Submit{Text: m.pastes.expand(sent), Bypass: m.bypass, Mode: m.permMode()})
	m.autoName(text)
	m.stats.start(text)
	was := m.busy
	m.busy = true // working from the moment it is sent
	return m.startSpin(was)
}

func (m *Model) handleIn(in wire.In) {
	if h, ok := in.(interface{ Hdr() wire.Header }); ok && h.Hdr().Session != "" {
		if _, isResult := in.(wire.Result); !isResult { // a result echoes the asker's session, maybe stale
			m.session = h.Hdr().Session
		}
	}
	switch v := in.(type) {
	case wire.History:
		m.showHistory(v)
	case wire.Text:
		m.busy = true
		m.tr.appendText(v.Delta)
	case wire.ChildText:
		m.tr.childText(v)
	case wire.ChildUsage:
		m.tr.childUsage(v)
	case wire.Thought:
		m.busy = true
		m.tr.appendThought(v.Delta)
	case wire.ThreadEvent:
		m.handleThreadEvent(v)
	case wire.ToolCall:
		if m.tr.updateCall(v) { // the same call again, now with its arguments
			break
		}
		m.busy = true
		m.stats.toolCall(v)
		m.tr.toolCall(v)
	case wire.ToolResult:
		m.tr.toolResult(v)
		// The total and the per-tool split count the same thing: finished
		// calls, since the footer's clock started (not a /resume's replay).
		name := v.Name
		if name == "" {
			name = m.stats.toolName[v.ID]
		}
		if !v.Replay {
			m.toolRuns++
			short := name // an agent CLI names a call by its whole command line
			if f := strings.Fields(name); len(f) > 0 {
				short = ansi.Truncate(f[0], 20, "…")
			}
			m.toolUse[short]++
		}
		m.stats.toolResult(v)
	case wire.Ask:
		a := v
		m.ask, m.choice = &a, 0
	case wire.Todo:
		m.todos = v.Items
	case wire.Usage:
		if v.Model == "" {
			v.Model = m.usage.Model
		}
		// Window is not carried over: 0 means this frame's model has no
		// known window, and the old one may be another model's.
		m.stats.usage(v.Model, v)
		m.usage = v
	case wire.Done:
		m.busy, m.cancelling = false, false
		m.askCodeMode() // a turn can fall back to normal tools
		m.ctlErr = ""
		switch { // esc cancels every queued turn too, each with its own done
		case strings.HasPrefix(v.Reason, "cancelled") && len(m.ctlQueue) > 0:
			m.ctlQueue = m.ctlQueue[1:]
		case strings.HasPrefix(v.Reason, "disconnected"):
			m.ctlQueue = nil
		}
		if strings.HasPrefix(v.Reason, "error") || strings.HasPrefix(v.Reason, "disconnected") {
			m.ctlErr = v.Reason
		}
		if !strings.HasPrefix(v.Reason, "rejected") { // the turn ended: its question can no longer be answered
			m.ask = nil
		}
		m.stats.done(v.Reason)
		m.tr.flush()
		// A failed turn must say why: after retries run out (e.g. HTTP 429)
		// the reason is the only sign the model never answered.
		if r := v.Reason; strings.HasPrefix(r, "error") || strings.HasPrefix(r, "rejected") || strings.HasPrefix(r, "disconnected") {
			m.tr.addErr("turn " + r)
		}
		m.cfg.Send(wire.Query{Name: "inventory"}) // MCP servers finish starting after launch: refresh the counts
		m.refreshUserCommands()
		m.tr.flush()
	case wire.Compacted:
		m.tr.addNote("context compacted")
		m.usage.Context = 0 // the old size no longer holds; the turn's usage reports the new one
	case wire.Notice:
		if v.AskID != "" && m.ask != nil && m.ask.ID == v.AskID {
			m.ask = nil
		}
		m.tr.addNote(v.Text)
		if m.focusThreadTr != nil { // it covers the main transcript
			m.focusThreadTr.addNote(v.Text)
			m.threadNotes = append(m.threadNotes, v.Text)
		}
		if from, to, ok := fallbackNotice(v.Text); ok { // "<from> failed (<cause>): switching to <to>"
			if m.fellFrom == "" {
				m.fellFrom = from
			}
			m.setModel(to)
		}
	case wire.Result:
		if v.Query == "mcp_untrusted" { // project MCP servers held back until trusted; an older server: error, ignored
			if !v.Error && v.Output != m.mcpUntrusted {
				m.mcpUntrusted = v.Output
				if v.Output != "" {
					m.tr.addNote(v.Output)
				}
			}
			break
		}
		if v.Query == "mcp" && !v.Error { // /mcp trust may have started servers: refresh the note and the counts
			m.cfg.Send(wire.Query{Name: "mcp_untrusted"})
			m.cfg.Send(wire.Query{Name: "inventory"})
		}
		if v.Query == "karya-sessions" {
			m.gotKaryaSessions(v)
			break
		}
		if v.Query == "import" {
			m.finishImport(v)
			break
		}
		if v.Query == "session_end" { // /clear closed the old session's scripts: nothing to show
			break
		}
		if v.Query == "commands" {
			m.setUserCommands(v)
			break
		}
		if v.Query == "inventory" && !v.Error {
			m.countInventory(v.Output)
		}
		if v.Query == "inventory" && (m.pick == nil || m.pickQuery != "inventory") {
			break // the footer's startup counts, not a panel
		}
		if m.pick != nil && v.Query == m.pickQuery {
			m.pick.loading = false
			if v.Error {
				if v.Query == "usage" && isUnknownQueryErr(v.Output) {
					break // older server: keep the local live session /usage panel open
				}
				m.pick = nil
				m.tr.addErr(v.Output)
				break
			}
			if v.Query == "usage" {
				if err := m.pick.fillUsage(m, v.Output); err != nil {
					m.pick = nil
					m.tr.addErr(err.Error())
				}
				break
			}
			if v.Query == "inventory" {
				if err := m.pick.fillContext(m, v.Output); err != nil {
					m.pick = nil
					m.tr.addErr(err.Error())
				}
				break
			}
			if v.Query == "providers" {
				m.pick.items = providerItems(v.Output)
				break
			}
			m.pick.items = modelItems(v.Output)
			for i, it := range m.pick.items {
				if it.current {
					m.pick.cursor = i
				}
			}
			break
		}
		if v.Query == "model" && m.quietModel {
			m.quietModel = false
			if !v.Error {
				cur, _, _ := strings.Cut(v.Output, " ")
				m.setModel(cur)
			}
			break
		}
		if v.Query == "codemode" {
			quiet := m.cmQuiet > 0
			if quiet {
				m.cmQuiet--
			}
			if !v.Error {
				m.setCodeMode(v.Output)
			}
			if quiet { // the footer's own question: no session yet is not worth a line
				break
			}
		}
		if v.Query == "harness" {
			quiet := m.hrQuiet > 0
			if quiet {
				m.hrQuiet--
			}
			if !v.Error {
				m.setHarnessMode(v.Output)
			}
			if quiet {
				break
			}
		}
		if v.Query == "plan" {
			quiet := m.planQuiet > 0
			if quiet {
				m.planQuiet--
			}
			if !v.Error {
				m.applyPlanResult(v.Output, !quiet)
			}
			if quiet {
				break
			}
		}
		if v.Query == "think" && !v.Error {
			m.setThinkLevel(v.Output)
		}
		if v.Query == "thread_op" {
			quiet := m.threadQuiet > 0
			if v.Error && m.tellPending > 0 { // a message that did not arrive is never silent
				m.tellPending--
				m.tellTr().addErr(v.Output)
				break
			}
			if !v.Error {
				told := m.tellPending
				m.handleThreadOpResult(v.Output)
				if m.tellPending < told {
					break
				}
			}
			if quiet {
				m.threadQuiet--
				break
			}
		}
		if v.Query == "handover" && m.clearPending {
			if v.Error {
				m.clearPending = false
				m.tr.addErr(v.Output + "  (session kept; /clear skip to start fresh without a note)")
				break
			}
			first, _, _ := strings.Cut(v.Output, "\n")
			m.tr.addNote(first)
			m.clear()
			break
		}
		if v.Query == "model" && m.pendingProvider != "" {
			id := m.pendingProvider
			m.pendingProvider = ""
			if v.Error && strings.Contains(v.Output, "no default model") {
				m.openModelsWith(id, "") // nothing to default to: let the user pick
				break
			}
		}
		if v.Error {
			m.tr.addErr(v.Output)
			if v.Query == "resume" { // the server refused it: there is no such session
				m.session = ""
			}
			break
		}
		if v.Query == "rewind" { // first line says what happened; the dropped prompt goes back to the composer
			head, rest, _ := strings.Cut(v.Output, "\n\nprompt: ")
			m.tr.addNote(head + " The lines above are still on screen but no longer sent.")
			m.rewindFrom = len(m.tr.blocks)
			m.comp.SetValue(rest)
			break
		}
		m.tr.addOut(v.Output)
		if v.Query == "model" { // "x" (show) or "a → b; ..." (switch): keep the status bar true
			cur := v.Output
			if _, after, ok := strings.Cut(cur, "→ "); ok {
				cur, _, _ = strings.Cut(after, ";")
			}
			cur, _, _ = strings.Cut(cur, " ")
			m.setModel(cur)
			if strings.Contains(v.Output, "→ ") { // the user's own pick ends the fallback
				m.fellFrom = ""
				m.askHarness() // --model shows its model before the server has switched: setModel sees no change
			}
		}
	case wire.Queued:
		if v.Position == 0 && len(m.ctlQueue) > 0 && m.ctlQueue[0] == v.Prompt {
			m.ctlQueue = m.ctlQueue[1:]
		} else if v.Position > 0 {
			m.ctlQueue = append(m.ctlQueue, v.Prompt)
		}
		if v.Position == 0 && !v.Replay { // the server says it runs now: working from this moment, not the first token
			if !m.busy {
				m.started = time.Now()
			}
			m.busy = true
		}
		if v.Position == 0 { // a turn started: draw its prompt unless this terminal just typed it
			if !v.Mine {
				if !v.Replay {
					m.turn++ // another terminal's or the server's own turn
				}
				m.autoName(v.Prompt)
				m.tr.addUser(v.Prompt)
				m.stats.start(v.Prompt)
			}
		} else {
			if !v.Mine && !v.Replay {
				m.turn++
			}
			m.tr.addNote(fmt.Sprintf("queued (#%d): %s", v.Position, v.Prompt))
		}
	}
}

func (m *Model) handleKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k, done, kcmd := m.keyHook(k) // keybindings.json (sessionux.go)
	if done {
		return m, kcmd
	}
	if m.pick != nil {
		p := m.pick
		done, cmd := p.key(m, k)
		if done && m.pick == p { // onPick may have opened another picker
			m.pick = nil
		}
		return m, cmd
	}
	if m.focus != nil {
		th := m.transcriptHeight() - 1
		switch k.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "esc", "q", "backspace":
			m.focus, m.focusTr = nil, nil
		case "left", "right":
			m.cycleAgent(k.String() == "right")
		case "up", "k":
			m.focusTr.scroll(1, th)
		case "down", "j":
			m.focusTr.scroll(-1, th)
		case "pgup":
			m.focusTr.scroll(th-1, th)
		case "pgdown":
			m.focusTr.scroll(-(th - 1), th)
		case "home", "g":
			m.focusTr.scroll(1<<30, th)
		case "end", "G":
			m.focusTr.offset = 0
		case "m": // write to it
			if m.focus.running() {
				id := m.focus.id
				m.focus, m.focusTr = nil, nil
				m.comp.SetValue("/tell " + id + " ")
			}
		}
		return m, nil
	}
	th := m.transcriptHeight()
	m.sendOnPaste = false // typing on after enter: the prompt is not finished
	switch k.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "ctrl+v": // clipboard image → saved PNG path; copied file → its path
		if m.ask == nil {
			return m, m.pasteClipboard()
		}
	case "ctrl+a":
		m.openSubPicker()
		return m, nil
	case "left", "right":
		if m.comp.Value() == "" && len(m.tr.subs()) > 0 {
			m.cycleAgent(k.String() == "right")
			return m, nil
		}
	case "ctrl+p":
		if m.ask == nil {
			m.pick = commandPicker()
		}
		return m, nil
	case "ctrl+o":
		m.tr.toggleExpand()
		return m, nil
	case "esc":
		if m.focusThread != nil {
			m.closeThreadFocus()
			return m, nil
		}
		if len(m.mentionHits()) > 0 || m.at.loading && !m.at.off { // close the @file menu, keep the text
			m.at.off = true
			return m, nil
		}
		if m.busy && !m.cancelling {
			m.cancelling = true // shown at once; Done confirms
			m.cfg.Send(wire.Cancel{})
		}
		return m, nil
	case "shift+tab":
		m.cycleMode()
		return m, nil
	case "pgup":
		m.tr.scroll(th-1, th)
		return m, nil
	case "pgdown":
		m.tr.scroll(-(th - 1), th)
		return m, nil
	case "ctrl+end":
		m.tr.offset = 0
		return m, nil
	case "enter":
		if m.completeMention() { // enter on the @file menu inserts the path
			return m, nil
		}
		if m.waitingPaste() { // sent when the paste lands (pasteLanded)
			m.sendOnPaste = true
			return m, nil
		}
		text := strings.TrimSpace(m.comp.Value())
		if m.ask != nil && text == "" {
			if opts := m.askOptions(); m.choice < len(opts) { // options may all be blank
				m.answer(opts[m.choice].send)
			}
			return m, nil
		}
		if m.ask != nil {
			m.cfg.Send(wire.Answer{AskID: m.ask.ID, Text: m.pastes.expand(text)}) // a paste made before the ask came
			m.tr.addNote(answerNote(m.ask.Prompt, text, m.askIsApproval()))
			m.ask = nil
			m.comp.Reset()
			return m, nil
		}
		if text == "" {
			return m, nil
		}
		if m.focusThread != nil && !strings.HasPrefix(text, "/") {
			m.sendToFocusedThread(m.pastes.expand(text))
			return m, nil
		}
		if p, ok := m.slashPrefix(); ok { // enter on the dropdown runs the highlighted command
			if ms := matches(p); len(ms) > 0 && !(len(ms) > 1 && ms[0].name == p && m.sugAt == 0) {
				c := ms[min(m.sugAt, len(ms)-1)]
				if strings.HasPrefix(c.args, "<") { // needs an argument
					m.complete()
					return m, nil
				}
				text = "/" + c.name
			}
			m.sugAt = 0
		}
		if handled, cmd := m.runSlash(text); handled {
			m.hist = append(m.hist, text)
			m.histAt = len(m.hist)
			m.comp.Reset()
			return m, cmd
		}
		cmd := m.submitText(text)
		m.comp.Reset()
		return m, cmd
	case "tab":
		if m.complete() {
			return m, nil
		}
	case "up", "down":
		// Showing a recalled history entry: keep walking history, even when
		// that entry is a slash command (its dropdown would trap the arrows).
		browsing := m.histAt < len(m.hist) && m.comp.Value() == m.hist[m.histAt]
		if n := m.menuLen(); n > 0 && !browsing {
			if k.String() == "up" {
				m.sugAt = (m.sugAt + n - 1) % n
			} else {
				m.sugAt = (m.sugAt + 1) % n
			}
			return m, nil
		}
		if n := len(m.askOptions()); m.ask != nil && m.comp.Value() == "" && n > 0 {
			if k.String() == "up" {
				m.choice = (m.choice + n - 1) % n
			} else {
				m.choice = (m.choice + 1) % n
			}
			return m, nil
		}
		if !browsing && m.rowBeyond(k.String() == "up") {
			break // the prompt wraps: move the cursor in it first
		}
		if m.comp.LineCount() <= 1 && len(m.hist) > 0 {
			switch {
			case k.String() == "up" && m.histAt > 0:
				if m.histAt == len(m.hist) {
					m.draft = m.comp.Value()
				}
				m.histAt--
			case k.String() == "down" && m.histAt < len(m.hist):
				m.histAt++
			default: // nothing older or newer: what is typed stays
				return m, nil
			}
			if m.histAt < len(m.hist) {
				m.comp.SetValue(m.hist[m.histAt])
			} else {
				m.comp.SetValue(m.draft)
			}
			return m, nil
		}
	}
	// Ask with fixed options: a single key that matches an option answers it.
	if m.ask != nil && m.comp.Value() == "" {
		for _, o := range m.askOptions() {
			if strings.EqualFold(k.String(), o.key) {
				m.answer(o.send)
				return m, nil
			}
		}
	}
	var cmd tea.Cmd
	m.comp, cmd = m.comp.Update(k)
	return m, cmd
}

// rowBeyond reports whether the composer has another screen row above (up) or
// below the cursor.
func (m *Model) rowBeyond(up bool) bool {
	li := m.comp.LineInfo()
	if up {
		return m.comp.Line() > 0 || li.RowOffset > 0
	}
	return m.comp.Line() < m.comp.LineCount()-1 || li.RowOffset < li.Height-1
}

var (
	askStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("11")).Bold(true)
)

func (m *Model) todoLine() string {
	parts := make([]string, 0, len(m.todos))
	for _, t := range m.todos {
		switch t.Status {
		case "done":
			parts = append(parts, okStyle.Render("✓ ")+dim.Render(t.Text))
		case "active":
			parts = append(parts, askStyle.Render("▶ "+t.Text))
		default:
			parts = append(parts, dim.Render("☐ ")+t.Text)
		}
	}
	return ansi.Truncate(strings.Join(parts, "   "), m.w, "…")
}

// startSpin starts the spinner when the model just became busy.
func (m *Model) startSpin(was bool) tea.Cmd {
	if m.busy && !was {
		m.started, m.frame = time.Now(), 0
	}
	if (m.busy || m.tr.anyRunning()) && !m.ticking { // one tick chain at a time
		m.ticking = true
		return tick()
	}
	return nil
}

func short(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

// statusLine is the dim footer under the composer: model and folder on the
// left, context use and shortcuts on the right.
// Version is shown in the header (set by the binary from its build info).
var Version = "dev"

// logo is the word kARya, two pixel rows per text row in half blocks: small
// letters around a big orange AR, the A an open curve. A narrow screen shows
// the AR alone.
var logo = [][3]string{
	{"▄   ", "▄█▀▀█▄ █▀▀▀▄", "        "},
	{"█▄▀ ", "▀█  █▀ █▄▄▄▀", " █ █ ▄▀█"},
	{"█ █ ", "▄█  █▄ █  ▀▄", " ▄▀  ▀▄█"},
}

// logoColor is the AR's orange, the same in every theme.
const logoColor = "#F97316"

// header is the top of the conversation: logo, name and version, model and
// mode, folder. It scrolls away with the conversation, like Claude Code's.
func (m *Model) header() []string {
	ar := lipgloss.NewStyle().Foreground(lipgloss.Color(logoColor))
	model := m.usage.Model
	if model == "" {
		model = "auto"
	}
	mode := "asks before changes"
	if m.bypass {
		mode = "bypass permissions"
	}
	dir := m.cfg.Dir
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(dir, home) {
		dir = "~" + strings.TrimPrefix(dir, home)
	}
	if dir == "" {
		dir = m.cfg.Folder
	}
	right := []string{
		lipgloss.NewStyle().Bold(true).Render("Karya") + dim.Render(" "+Version) + m.nameTag(),
		dim.Render(model + " · " + m.harnessLabel() + " · " + mode),
		dim.Render(dir),
	}
	out := []string{""}
	for i := range logo {
		mark := ar.Render(logo[i][1])
		if m.w >= 72 {
			mark = logo[i][0] + mark + logo[i][2]
		}
		out = append(out, " "+mark+"  "+ansi.Truncate(right[i], m.w-ansi.StringWidth(mark)-3-margin, "…"))
	}
	if m.invSkills >= 0 {
		out = append(out, "", dim.Render(fmt.Sprintf(" %d skills · %d MCP servers · %d tools  ·  ctrl+p commands · /mode · /usage · /context", m.invSkills, m.invMCP, m.invTools)))
	}
	return append(out, "")
}

// margin is the blank columns left and right of everything but the footer.
const margin = 2

var (
	panelBg  = lipgloss.Color("235")
	footerBg = lipgloss.Color("234")
)

// composer is the input panel: a coloured bar down the left edge (accent;
// red in bypass; it glows/pulses with the turn), the input, a blank line,
// and the info line: mode · model provider · folder.
func (m *Model) composer() string {
	bar := lipgloss.NewStyle().Foreground(m.halo()).Background(panelBg).Render("┃  ")
	if !m.busy && m.ask == nil {
		switch m.permMode() {
		case "bypass":
			bar = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Background(panelBg).Render("┃  ")
		case "plan":
			bar = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Background(panelBg).Render("┃  ")
		}
	}
	bg := lipgloss.NewStyle().Background(panelBg)
	row := func(s string) string { // pad separately: s's own resets would end a wrapping background
		return bar + s + bg.Render(strings.Repeat(" ", max(0, m.w-3-ansi.StringWidth(s))))
	}
	out := []string{row("")} // padding above the input
	for _, l := range strings.Split(m.inputView(), "\n") {
		out = append(out, row(l))
	}
	out = append(out, row(""), row(m.infoLine()), row("")) // and below the info line
	return strings.Join(out, "\n")
}

// infoLine: permission mode (shift+tab) · model provider · folder.
func (m *Model) infoLine() string {
	on := func(st lipgloss.Style) lipgloss.Style { return st.Background(panelBg) }
	d := on(dim)
	mode := on(lipgloss.NewStyle().Foreground(modeCol).Bold(true)).Render("Default") + d.Render(" asks first")
	switch m.permMode() {
	case "plan":
		mode = on(lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)).Render("Plan") + d.Render(" read-only")
	case "bypass":
		mode = on(lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)).Render("Bypass") + d.Render(" no asks")
	}
	model, prov := m.usage.Model, ""
	if p, id, ok := strings.Cut(model, "/"); ok {
		prov, model = p, id
	}
	if model == "" {
		model = "auto"
	}
	s := mode + d.Render(" · ") + on(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255"))).Render(model)
	if prov != "" {
		s += d.Render(" " + prov)
	}
	if m.harnessMode == "off" {
		own := "its own tools"
		if prov != "" {
			own = prov + "'s own tools"
		}
		s += d.Render(" · harness off (" + own + ")")
	} else if m.harnessMode == "freehand" || m.harnessMode == "codemode" {
		s += d.Render(" · harness ") + on(lipgloss.NewStyle().Foreground(accent).Bold(true)).Render(m.harnessLabel())
	} else if m.harnessMode == "standard" {
		s += d.Render(" · harness standard")
	}
	if m.cfg.Folder != "" {
		s += d.Render(" · ") + on(lipgloss.NewStyle().Foreground(lipgloss.Color("250"))).Render(m.cfg.Folder)
	}
	s += d.Render("   shift+tab mode")
	if n := len(m.tr.subs()); n > 0 {
		s += d.Render(fmt.Sprintf(" · ← → %d agent%s", n, map[bool]string{true: "", false: "s"}[n == 1]))
	}
	return ansi.Truncate(s, m.w-4, "…")
}

// statusLine is the full-width footer: the folder path on the left; context,
// MCP, skills, tool use, turns, session time and the palette key on the right.
func (m *Model) statusLine() string {
	if s, ok := m.customStatus(); ok { // statusLine command (statusline.go)
		return s
	}
	w := m.outer
	if w == 0 {
		w = m.w
	}
	bg := lipgloss.NewStyle().Background(footerBg)
	d := dim.Background(footerBg)
	hi := lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(footerBg)
	sep := d.Render(" · ")

	left := shortPath(m.cfg.Dir)
	if left == "" {
		left = m.cfg.Folder
	}
	if wt := m.cfg.Worktree; wt != nil {
		tag := "⎇ " + wt.Name
		if wt.Branch != "" && wt.Branch != wt.Name {
			tag += " (" + wt.Branch + ")"
		}
		left += "  " + tag
	}

	var right []string
	if m.tr.offset > 0 {
		right = append(right, hi.Render(fmt.Sprintf("↑%d", m.tr.offset))+d.Render(" ctrl+end"))
	}
	if m.fellFrom != "" {
		right = append(right, hi.Render("↪ "+m.usage.Model))
	}
	if m.usage.Context > 0 {
		c := lipgloss.Color("2")
		ctx := short(m.usage.Context)
		if m.usage.Window > 0 {
			pct := m.usage.Context * 100 / m.usage.Window
			switch {
			case pct >= 80:
				c = lipgloss.Color("1")
			case pct >= 50:
				c = lipgloss.Color("3")
			}
			ctx += fmt.Sprintf(" (%d%%)", pct)
			right = append(right, miniBar(pct, c)+bg.Render(" ")+lipgloss.NewStyle().Foreground(c).Background(footerBg).Render(ctx))
		} else {
			right = append(right, hi.Render(ctx))
		}
	}
	if m.invSkills >= 0 {
		right = append(right, hi.Render(fmt.Sprint(m.invMCP))+d.Render(" mcp"), hi.Render(fmt.Sprint(m.invSkills))+d.Render(" skills"))
	}
	if m.cmState != "" && m.harnessMode != "off" { // an agent CLI has no Code Mode
		if m.cmState == "on" {
			right = append(right, d.Render("code ")+okStyle.Background(footerBg).Render("on"))
		} else {
			right = append(right, d.Render("code off"))
		}
	}
	if m.toolRuns > 0 {
		if bd := footerToolBreakdown(m.toolUse, 3); bd != "" {
			right = append(right, hi.Render(fmt.Sprint(m.toolRuns))+d.Render(" tools ("+bd+")"))
		} else {
			right = append(right, hi.Render(fmt.Sprint(m.toolRuns))+d.Render(" tools"))
		}
	}
	if m.turn > 0 {
		// The span the turns were counted over (since this terminal opened the
		// session, or /clear, /resume), not a turn's or the session's age.
		right = append(right, hi.Render(fmt.Sprint(m.turn))+d.Render(" turns in "+fmtDur(time.Since(m.since))))
	}
	if time.Since(m.copied) < 2*time.Second {
		right = append([]string{okStyle.Background(footerBg).Render("✓ copied")}, right...)
	}
	if m.thinkLevel != "" && m.thinkLevel != "off" {
		right = append(right, d.Render("think ")+hi.Render(m.thinkLevel))
	}
	if st := m.ux.style; st != "" && st != "default" { // output style (sessionux.go)
		right = append(right, d.Render("style ")+hi.Render(st))
	}
	if m.busy {
		right = append(right, hi.Render("esc")+d.Render(" interrupt"))
	} else {
		right = append(right, hi.Render("ctrl+p")+d.Render(" commands"))
	}
	if Version != "" { // which build this terminal is
		right = append(right, d.Render(Version))
	}
	r := strings.Join(right, sep) + bg.Render(strings.Repeat(" ", margin))
	l := bg.Render(strings.Repeat(" ", margin)) + d.Render(left)
	if room := w - ansi.StringWidth(r) - margin - 2; ansi.StringWidth(left) > room && room > 8 {
		// keep the end of a long path: "…/project/dir" (cut by width: wide runes)
		left = ansi.TruncateLeft(left, ansi.StringWidth(left)-room+1, "…")
		l = bg.Render(strings.Repeat(" ", margin)) + d.Render(left)
	}
	gap := w - ansi.StringWidth(l) - ansi.StringWidth(r)
	if gap < 1 { // narrow: drop the path first
		l = bg.Render(strings.Repeat(" ", margin))
		gap = max(0, w-ansi.StringWidth(l)-ansi.StringWidth(r))
		if gap == 0 {
			return ansi.Truncate(l+r, w, "")
		}
	}
	return l + bg.Render(strings.Repeat(" ", gap)) + r
}

// footerToolBreakdown formats up to limit most-used tools as "a×2, b×1"
// (ties broken alphabetically), appending ", +N more" when truncated.
func footerToolBreakdown(use map[string]int, limit int) string {
	if len(use) == 0 || limit <= 0 {
		return ""
	}
	type pair struct {
		name string
		n    int
	}
	pairs := make([]pair, 0, len(use))
	for k, v := range use {
		if v > 0 {
			pairs = append(pairs, pair{k, v})
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].n != pairs[j].n {
			return pairs[i].n > pairs[j].n
		}
		return pairs[i].name < pairs[j].name
	})
	shown := min(limit, len(pairs))
	parts := make([]string, 0, shown+1)
	for _, p := range pairs[:shown] {
		parts = append(parts, fmt.Sprintf("%s×%d", p.name, p.n))
	}
	if rem := len(pairs) - shown; rem > 0 {
		parts = append(parts, fmt.Sprintf("+%d more", rem))
	}
	return strings.Join(parts, ", ")
}

// miniBar is a 6-cell context gauge.
func miniBar(pct int, c color.Color) string {
	n := min(6, max(0, (pct*6+50)/100))
	return lipgloss.NewStyle().Foreground(c).Background(footerBg).Render(strings.Repeat("▰", n)) +
		dim.Background(footerBg).Render(strings.Repeat("▱", 6-n))
}

// setModel records the session's model. A different model drops the
// context number and window: both belonged to the old model, and the next
// usage frame reports the new one's.
// fallbackNotice reads the server's model-switch notice.
func fallbackNotice(s string) (from, to string, ok bool) {
	i := strings.Index(s, " failed (")
	j := strings.LastIndex(s, "): switching to ")
	if i <= 0 || j < i {
		return "", "", false
	}
	return s[:i], strings.TrimSpace(s[j+len("): switching to "):]), true
}

func (m *Model) setModel(cur string) {
	if cur != m.usage.Model {
		m.usage.Context, m.usage.Window = 0, 0
		m.askHarness() // an agent (ACP, exec) runs its own tools, whatever harness is set
	}
	m.usage.Model = cur
}

// askCodeMode asks the server whether Code Mode is on for this session; the
// reply updates the footer and prints nothing (see setCodeMode).
func (m *Model) askCodeMode() {
	m.cmQuiet++
	m.cfg.Send(wire.Query{Name: "codemode"})
}

func (m *Model) askHarness() {
	m.hrQuiet++
	m.cfg.Send(wire.Query{Name: "harness"})
}

func (m *Model) setHarnessMode(out string) {
	first, _, _ := strings.Cut(out, "\n")
	switch {
	case strings.Contains(first, "brings its own tools"): // ACP, exec: no harness applies
		m.harnessMode = "off"
	case strings.HasPrefix(first, "harness: freehand"):
		m.harnessMode = "freehand"
	case strings.HasPrefix(first, "harness: codemode"):
		m.harnessMode = "codemode"
	case strings.HasPrefix(first, "harness: standard"):
		m.harnessMode = "standard"
	}
}

func (m *Model) permMode() string {
	if m.bypass {
		return "bypass"
	}
	if m.mode == "plan" {
		return "plan"
	}
	return "default"
}

func (m *Model) setPermMode(mode string) {
	if mode == "" {
		mode = "default"
	}
	m.mode = mode
	m.bypass = mode == "bypass"
}

// cycleMode cycles permission mode: default → plan → bypass → default.
func (m *Model) cycleMode() {
	switch m.permMode() {
	case "default":
		m.setPermMode("plan")
		m.planQuiet++
		m.cfg.Send(wire.Query{Name: "plan", Arg: "on"})
	case "plan":
		m.setPermMode("bypass")
		m.planQuiet++
		m.cfg.Send(wire.Query{Name: "plan", Arg: "off"})
	default: // "bypass"
		m.setPermMode("default")
	}
}

// applyPlanResult parses the server's /plan response and syncs local mode & model.
// When syncMode is false (a quiet shift+tab sync reply), only the model name is
// updated so rapid shift+tab presses are never clobbered by an in-flight reply.
func (m *Model) applyPlanResult(out string, syncMode bool) {
	first, _, _ := strings.Cut(out, "\n")
	switch {
	case strings.HasPrefix(first, "plan mode: on"):
		if syncMode {
			m.setPermMode("plan")
		}
		if _, after, ok := strings.Cut(first, "(model: "); ok {
			if model, _, ok := strings.Cut(after, ")"); ok && strings.TrimSpace(model) != "" {
				m.setModel(strings.TrimSpace(model))
			}
		}
	case strings.HasPrefix(first, "plan mode: off"):
		if syncMode && m.permMode() == "plan" {
			m.setPermMode("default")
		}
		if _, after, ok := strings.Cut(first, "(restored "); ok {
			if model, _, ok := strings.Cut(after, ")"); ok && strings.TrimSpace(model) != "" {
				m.setModel(strings.TrimSpace(model))
			}
		}
	}
}

// setThinkLevel parses "thinking: <level> (<why>)" from a /think reply.
func (m *Model) setThinkLevel(out string) {
	first, _, _ := strings.Cut(out, "\n")
	if rest, ok := strings.CutPrefix(first, "thinking: "); ok {
		lv, _, _ := strings.Cut(rest, " ")
		m.thinkLevel = strings.TrimSpace(lv)
	}
}

func (m *Model) harnessLabel() string {
	switch m.harnessMode {
	case "off":
		return "harness off"
	case "freehand":
		return "freehand"
	case "codemode":
		return "codemode"
	default:
		return "standard"
	}
}

func (m *Model) openHarnessPicker() {
	cur := m.harnessMode
	if cur == "" {
		cur = "standard"
	}
	mark := func(id, desc string) string {
		if id == cur {
			return "● " + desc
		}
		return desc
	}
	m.pick = &picker{
		title: "Harness Mode",
		items: []pickItem{
			{label: "Standard (default)", detail: mark("standard", "full Karya tools, skills, MCP, tiered loading"), value: "standard"},
			{label: "Freehand", detail: mark("freehand", "minimal prompt + bash + history pruning"), value: "freehand"},
			{label: "CodeMode", detail: mark("codemode", "fast local JS REPL & Poll (Karya clicodemode, no Node)"), value: "codemode"},
		},
		onPick: func(m *Model, it pickItem) tea.Cmd {
			m.cfg.Send(wire.Query{Name: "harness", Arg: it.value})
			return nil
		},
	}
}

// setCodeMode reads "code mode: on (why)" / "code mode: off (why)" from the
// first line of a /codemode reply.
func (m *Model) setCodeMode(out string) {
	first, _, _ := strings.Cut(out, "\n")
	switch {
	case strings.HasPrefix(first, "code mode: on"):
		m.cmState = "on"
	case strings.HasPrefix(first, "code mode: off"):
		m.cmState = "off"
	}
}

// countInventory keeps the footer's skills / MCP / tool counts.
func (m *Model) countInventory(out string) {
	var inv inventory
	if json.Unmarshal([]byte(out), &inv) == nil {
		m.invSkills, m.invTools = len(inv.Skills), len(inv.Tools)
		m.invMCP = 0
		for _, s := range inv.MCP { // failed or disabled servers bring no tools
			if s.Status == "connected" {
				m.invMCP++
			}
		}
		m.usage.Window = inv.Window // the session's model now; 0 = unknown
	}
}

// busyLine is the spinner shown above the composer while a turn runs.
func (m *Model) busyLine() string {
	el := time.Since(m.started).Truncate(time.Second)
	f := spinFrames[m.frame%len(spinFrames)]
	if m.cancelling {
		return ansi.Truncate(" "+askStyle.Render(f+" Cancelling…"), m.w, "…")
	}
	s := lipgloss.NewStyle().Foreground(accent).Render(f+" ") + shimmer("Working…", m.frame) + dim.Render(fmt.Sprintf(" (%s · esc to interrupt)", el))
	return ansi.Truncate(" "+s, m.w, "…")
}

// shimmer draws text with a bright band sweeping left to right, one step
// per spinner frame.
func shimmer(text string, frame int) string {
	r := []rune(text)
	pos := frame % (len(r) + 8)
	var b strings.Builder
	for i, c := range r {
		col := accent
		switch d := i - pos + 4; {
		case d == 0:
			col = glow
		case d == -1 || d == 1:
			col = lipgloss.Color(pulse[len(pulse)/2-1])
		}
		b.WriteString(lipgloss.NewStyle().Foreground(col).Bold(true).Render(string(c)))
	}
	return b.String()
}

// halo is the composer's border colour: a soft glow while typing, a flash
// right after sending, a slow pulse while the agent works.

func (m *Model) halo() color.Color {
	switch {
	case m.ask != nil:
		return lipgloss.Color("11")
	case m.busy && time.Since(m.started) < 400*time.Millisecond:
		return glow // just sent
	case m.busy:
		return lipgloss.Color(pulse[m.frame%len(pulse)])
	case m.comp.Value() != "":
		return accent
	default:
		return soft
	}
}

// ViewString renders the screen. Exposed for headless benchmarks/tests.
func (m *Model) ViewString() string {
	th := m.transcriptHeight()
	var lines []string
	if m.focus != nil {
		head := subStyle.Render("◆ "+m.focus.kind) + "  " + m.focus.desc
		hint := "esc back · ↑↓ scroll"
		if m.focus.running() {
			hint = "m message · " + hint
		}
		hw := ansi.StringWidth(hint) + 2
		head = ansi.Truncate(head, m.w-hw-2, "…")
		head += strings.Repeat(" ", max(1, m.w-ansi.StringWidth(head)-hw)) + dim.Render(hint)
		lines = append([]string{head}, m.focusTr.view(th-1)...)
	} else if m.focusThread != nil && m.focusThreadTr != nil {
		lines = append([]string{m.threadFocusHeader()}, m.focusThreadTr.view(th-1)...)
	} else {
		lines = m.topDown(th)
	}
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l)
	}
	if len(m.todos) > 0 {
		b.WriteByte('\n')
		b.WriteString(m.todoLine())
	}
	if m.ask != nil {
		for _, l := range m.askBox() {
			b.WriteByte('\n')
			b.WriteString(l)
		}
	}
	m.sugTop = -1
	if rows := m.suggestRows(); len(rows) > 0 {
		m.sugTop = strings.Count(b.String(), "\n") + 1
		for _, l := range rows {
			b.WriteByte('\n')
			b.WriteString(l)
		}
	}
	if m.busy {
		b.WriteByte('\n')
		b.WriteString(m.busyLine())
	}
	m.pickTop = strings.Count(b.String(), "\n") + 1
	if m.pick != nil {
		for _, l := range m.pick.view(m.w) {
			b.WriteByte('\n')
			b.WriteString(l)
		}
	}
	b.WriteByte('\n')
	b.WriteString("\n") // air between the conversation and the input panel
	m.compTop = strings.Count(b.String(), "\n")
	b.WriteString(m.composer())
	m.stripTop = -1
	if rows := m.agentRows(); len(rows) > 0 {
		m.stripTop = strings.Count(b.String(), "\n") + 1
		for _, l := range rows {
			b.WriteByte('\n')
			b.WriteString(l)
		}
	}
	pad := strings.Repeat(" ", margin)
	body := strings.Split(b.String(), "\n")
	// Never taller than the window: the terminal drops the bottom rows, and
	// the input is down there. Lose the top of the conversation instead.
	if cut := len(body) - max(1, m.h-1); cut > 0 {
		body = body[cut:]
		m.pickTop -= cut
		m.compTop -= cut
		for _, p := range []*int{&m.sugTop, &m.stripTop} {
			if *p >= 0 {
				*p = max(-1, *p-cut)
			}
		}
	}
	for i := range body {
		body[i] = pad + body[i]
	}
	screen := append(body, m.statusLine())
	m.screen = screen
	if m.selFrom >= 0 {
		sa, sb := m.selSpan()
		y0, x0, y1, x1 := sa[0], sa[1], sb[0], sb[1]
		sel := lipgloss.NewStyle().Background(selectBg).Foreground(lipgloss.Color("255"))
		out := make([]string, len(screen))
		copy(out, screen)
		for y := y0; y <= y1 && y < len(out); y++ {
			if y < 0 {
				continue
			}
			t := ansi.Strip(out[y])
			a, b := 0, max(m.outer, ansi.StringWidth(t))
			if y == y0 {
				a = x0
			}
			if y == y1 {
				b = x1 + 1
			}
			if b <= a {
				continue
			}
			t += strings.Repeat(" ", max(0, b-ansi.StringWidth(t)))
			out[y] = ansi.Cut(t, 0, a) + sel.Render(ansi.Cut(t, a, b)) + ansi.Cut(t, b, max(b, ansi.StringWidth(t)))
		}
		return strings.Join(out, "\n")
	}
	return strings.Join(screen, "\n")
}

func (m *Model) View() tea.View {
	v := tea.NewView(m.ViewString())
	v.WindowTitle = m.title()
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.Cursor = m.cursor()
	return v
}

// ComposerValue is the composer's current text (for tests/benchmarks).
func (m *Model) ComposerValue() string { return m.comp.Value() }

type askOpt struct{ label, key, send string }

// askOptions are the choices in the ask popup: the server's options, or
// Allow / Deny for a plain permission question.
func (m *Model) askOptions() []askOpt {
	if m.ask == nil {
		return nil
	}
	if len(m.ask.Options) == 0 {
		return []askOpt{{"Allow", "y", "yes"}, {"Deny", "n", "no"}}
	}
	out := make([]askOpt, 0, len(m.ask.Options))
	for _, o := range m.ask.Options {
		if o != "" {
			out = append(out, askOpt{o, strings.ToLower(string([]rune(o)[:1])), o}) // first rune, not byte: "Über" -> "ü"
		}
	}
	return out
}

func (m *Model) answer(text string) {
	m.cfg.Send(wire.Answer{AskID: m.ask.ID, Text: text})
	m.tr.addNote(answerNote(m.ask.Prompt, text, m.askIsApproval()))
	m.ask = nil
	m.comp.Reset()
}

// askIsApproval: the open ask is a permission prompt (allow or not), where
// the server takes only an explicit allow as yes; anything else typed
// refuses the call and is passed to the model. Other asks are questions,
// where typed text is the answer.
func (m *Model) askIsApproval() bool {
	if m.ask == nil {
		return false
	}
	for _, o := range m.ask.Options {
		switch strings.ToLower(o) {
		case "yes", "always", "no", "":
		default:
			return false
		}
	}
	return true
}

// askBox is the permission/question popup drawn above the composer.
func (m *Model) askBox() []string {
	if m.ask == nil {
		return nil
	}
	w := m.w
	body := []string{askStyle.Render("? ") + lipgloss.NewStyle().Bold(true).Render(ansi.Wrap(m.ask.Prompt, w-6, " ")), ""}
	for i, o := range m.askOptions() {
		line := fmt.Sprintf("  %s  %s", o.label, dim.Render("("+o.key+")"))
		if i == m.choice {
			line = lipgloss.NewStyle().Foreground(accent).Bold(true).Render("❯ "+o.label) + dim.Render("  ("+o.key+")")
		}
		body = append(body, line)
	}
	hint := "↑↓ choose · enter confirm · or type an answer"
	if m.askIsApproval() {
		hint = "↑↓ choose · enter confirm · or type what to do instead (refuses this call)"
	}
	body = append(body, "", dim.Render(hint))
	box := boxStyle.BorderForeground(lipgloss.Color("11")).Width(w).Render(strings.Join(body, "\n"))
	return strings.Split(box, "\n")
}

// openSub shows a sub-agent full screen.
func (m *Model) openSub(s *subAgent) {
	m.focus = s
	m.focusTr = s.detail(m.w)
	m.focusTr.offset = 0
}

// refreshFocus rebuilds the open sub-agent view after new events, keeping
// the reader's scroll position.
func (m *Model) refreshFocus() {
	if m.focus == nil {
		return
	}
	off := m.focusTr.offset
	m.focusTr = m.focus.detail(m.w)
	m.focusTr.offset = off
}

// openSubPicker lists this session's persistent threads and sub-agents; enter opens one.
func (m *Model) openSubPicker() {
	var items []pickItem
	for i := len(m.threads) - 1; i >= 0; i-- { // newest first
		th := m.threads[i]
		items = append(items, pickItem{
			label:  fmt.Sprintf("thread %s (%s)", th.Name, th.ID),
			detail: th.summaryDetail(),
			value:  "thread:" + th.ID,
		})
	}
	subs := m.tr.subs()
	for i := len(subs) - 1; i >= 0; i-- { // newest first
		s := subs[i]
		state := "running " + fmtDur(s.elapsed())
		if !s.running() {
			state = "done " + fmtDur(s.elapsed())
			if !s.result.OK {
				state = "failed"
			}
		}
		items = append(items, pickItem{label: s.kind + " · " + s.desc, detail: fmt.Sprintf("%d tools · %s", len(s.tools), state), value: s.id})
	}
	if len(items) == 0 {
		items = []pickItem{{label: "no threads or sub-agents in this session yet", detail: "spawn them with thread_spawn or task"}}
	}
	m.pick = &picker{title: "Threads & Sub-agents", items: items, onPick: func(m *Model, it pickItem) tea.Cmd {
		if id, ok := strings.CutPrefix(it.value, "thread:"); ok {
			for _, th := range m.threads {
				if th.ID == id {
					m.openThread(th)
					return nil
				}
			}
			return nil
		}
		for _, s := range m.tr.subs() {
			if s.id == it.value {
				m.openSub(s)
			}
		}
		return nil
	}}
}

// selSpan orders the selection: start (row, col) then end (row, col).
func (m *Model) selSpan() (a, b [2]int) {
	a, b = [2]int{m.selFrom, m.selFromX}, [2]int{m.selTo, m.selToX}
	if a[0] > b[0] || (a[0] == b[0] && a[1] > b[1]) {
		a, b = b, a
	}
	return
}

// selection is the text under the mouse selection: the exact cells on the
// first and last rows, whole rows between, without margins, panel bars and
// trailing spaces.
func (m *Model) selection() string {
	a, b := m.selSpan()
	var out []string
	for y := max(0, a[0]); y <= b[0] && y < len(m.screen); y++ {
		t := ansi.Strip(m.screen[y])
		w := ansi.StringWidth(t)
		from, to := 0, w
		if y == a[0] {
			from = a[1]
		}
		if y == b[0] {
			to = b[1] + 1
		}
		to = min(to, w)
		if from >= to {
			out = append(out, "")
			continue
		}
		t = ansi.Cut(t, from, to)
		if from == 0 {
			t = strings.TrimPrefix(t, strings.Repeat(" ", margin))
			for _, p := range []string{"┃ ", "│ "} {
				t = strings.TrimPrefix(t, p)
			}
		}
		out = append(out, strings.TrimRight(t, " │"))
	}
	m.selFrom = -1
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// clickDropdown picks a slash or @file dropdown row clicked at screen row y.
func (m *Model) clickDropdown(y int) bool {
	rows := m.suggestRows()
	if m.sugTop < 0 || y < m.sugTop || y >= m.sugTop+len(rows) {
		return false
	}
	top := max(0, m.sugAt-maxSuggest+1)
	if i := top + y - m.sugTop; i < m.menuLen() {
		m.sugAt = i
		m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	return true
}

// evictAfter is how long a finished, unviewed sub-agent stays in the strip
// (Claude Code: 30 s). Failed ones stay.
const evictAfter = 30 * time.Second

// stripSubs are the sub-agents in the strip: running, failed, the one on
// screen, and those finished in the last 30 s.
func (m *Model) stripSubs() []*subAgent {
	var out []*subAgent
	for _, sa := range m.tr.subs() {
		if sa.running() || m.focus == sa || !sa.result.OK || time.Since(sa.endAt) < evictAfter {
			out = append(out, sa)
		}
	}
	return out
}

// stripRows splits the strip: the agents shown one per row, and how many
// finished ones fold into a single "N idle agents" row (3 or more, as
// Claude Code does; the one on screen and failed ones always get a row).
func (m *Model) stripRows() ([]*subAgent, int) {
	var shown, idle []*subAgent
	for _, sa := range m.stripSubs() {
		if !sa.running() && sa.result.OK && m.focus != sa {
			idle = append(idle, sa)
		} else {
			shown = append(shown, sa)
		}
	}
	if len(idle) >= 3 {
		return shown, len(idle)
	}
	return append(shown, idle...), 0
}

// agentRows is the agent strip under the input panel: main, then each
// sub-agent (⏺ = on screen, ◯ = not; colour = running/done/failed), its
// task, and "elapsed · ↓tokens · tools".
func (m *Model) agentRows() []string {
	subs, idle := m.stripRows()
	if len(subs) == 0 && idle == 0 {
		return nil
	}
	glyph := func(on bool, st lipgloss.Style) string {
		if on {
			return st.Render("⏺")
		}
		return dim.Render("◯")
	}
	rows := []string{"", " " + glyph(m.focus == nil, lipgloss.NewStyle().Foreground(accent)) + " " + lipgloss.NewStyle().Bold(m.focus == nil).Render("main")}
	for _, sa := range subs {
		st := sa.stateStyle()
		state := sa.status()
		left := " " + glyph(m.focus == sa, st) + " " + st.Render(sa.kind) + "  " + sa.desc
		left = ansi.Truncate(left, m.w-ansi.StringWidth(state)-3, "…")
		rows = append(rows, left+strings.Repeat(" ", max(1, m.w-ansi.StringWidth(left)-ansi.StringWidth(state)))+dim.Render(state))
	}
	if idle > 0 {
		rows = append(rows, " "+dim.Render(fmt.Sprintf("◯ %d idle agents", idle))+dim.Render("   ctrl+a lists them"))
	}
	return rows
}

// clickStrip switches to the agent whose strip row was clicked.
func (m *Model) clickStrip(y int) bool {
	subs, idle := m.stripRows()
	if m.stripTop < 0 || len(subs)+idle == 0 {
		return false
	}
	i := y - m.stripTop - 1 // row 0 is the blank line
	switch {
	case i == 0:
		m.focus, m.focusTr = nil, nil
	case i >= 1 && i <= len(subs):
		m.openSub(subs[i-1])
	case idle > 0 && i == len(subs)+1:
		m.openSubPicker()
	default:
		return false
	}
	return true
}

// cycleAgent moves the screen between main and the sub-agents.
func (m *Model) cycleAgent(next bool) {
	subs := m.stripSubs()
	cur := 0
	for i, sa := range subs {
		if m.focus == sa {
			cur = i + 1
		}
	}
	n := len(subs) + 1
	if next {
		cur = (cur + 1) % n
	} else {
		cur = (cur + n - 1) % n
	}
	if cur == 0 {
		m.focus, m.focusTr = nil, nil
	} else {
		m.openSub(subs[cur-1])
	}
}

// topDown lays the header and the conversation from the top while they fit,
// leaving the space below empty; once they don't, the newest lines stay at
// the bottom and the header scrolls away. tr.viewBlock is kept in step so
// clicks still find their blocks.
func (m *Model) topDown(h int) []string {
	tl := m.tr.view(h)
	vb := m.tr.viewBlock
	n := min(m.tr.lineCount(), h) // real lines at the bottom of tl
	hdr := m.header()
	if m.tr.offset > 0 || n+len(hdr) > h {
		if n+len(hdr) <= h || m.tr.offset > 0 {
			return tl
		}
		// partly scrolled: header tail + conversation
		keep := h - n
		lines := append(append([]string{}, hdr[len(hdr)-keep:]...), tl[h-n:]...)
		blocks := append(make([]int, keep), vb[h-n:]...)
		for i := 0; i < keep; i++ {
			blocks[i] = -1
		}
		m.tr.viewBlock = blocks
		return lines
	}
	lines := append(append([]string{}, hdr...), tl[h-n:]...)
	blocks := make([]int, 0, h)
	for range hdr {
		blocks = append(blocks, -1)
	}
	blocks = append(blocks, vb[h-n:]...)
	for len(lines) < h {
		lines = append(lines, "")
		blocks = append(blocks, -1)
	}
	m.tr.viewBlock = blocks
	return lines
}

// nameTag is " · <session name>" for the header, or "".
func (m *Model) nameTag() string {
	if m.sessName == "" {
		return ""
	}
	return dim.Render(" · ") + lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Render(m.sessName)
}

// autoName names the session from its first prompt (a few words), unless it
// has a name already; the name is kept per session in the folder.
func (m *Model) autoName(prompt string) {
	if m.sessName != "" || strings.HasPrefix(prompt, "/") {
		return
	}
	if n := loadSessionName(m.cfg.Dir, m.session); n != "" {
		m.sessName = n
		return
	}
	words := strings.Fields(prompt)
	if len(words) > 6 {
		words = words[:6]
	}
	m.sessName = ansi.Truncate(strings.Join(words, " "), 40, "…")
}

// setName is /name: name (or rename) the session and remember it.
func (m *Model) setName(name string) {
	m.sessName = strings.TrimSpace(name)
	saveSessionName(m.cfg.Dir, m.session, m.sessName)
}

// title is the terminal tab title: state, agent, session name, folder.
func (m *Model) title() string {
	mark := "✻"
	switch {
	case m.ask != nil:
		mark = "?"
	case m.busy:
		mark = spinFrames[m.frame%len(spinFrames)]
	}
	parts := []string{mark + " Karya"}
	if m.focus != nil {
		parts[0] += " ▸ " + m.focus.kind
	}
	if m.sessName != "" {
		parts = append(parts, ansi.Truncate(m.sessName, 32, "…"))
	}
	if m.cfg.Folder != "" {
		parts = append(parts, m.cfg.Folder)
	}
	return strings.Join(parts, " · ")
}

func sessionNamesFile(dir string) string { return filepath.Join(dir, ".karya", "session-names.json") }

func loadSessionName(dir, session string) string {
	if dir == "" || session == "" {
		return ""
	}
	var names map[string]string
	if b, err := os.ReadFile(sessionNamesFile(dir)); err == nil {
		json.Unmarshal(b, &names)
	}
	return names[session]
}

func saveSessionName(dir, session, name string) {
	if dir == "" || session == "" {
		return
	}
	names := map[string]string{}
	if b, err := os.ReadFile(sessionNamesFile(dir)); err == nil {
		json.Unmarshal(b, &names)
	}
	names[session] = name
	b, _ := json.MarshalIndent(names, "", "  ")
	os.MkdirAll(filepath.Dir(sessionNamesFile(dir)), 0o700)
	os.WriteFile(sessionNamesFile(dir), b, 0o600)
}

// shortPath is a folder for the footer: ~ for home, and only the last two
// parts of a long path ("…/project/sub").
func shortPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		p = "~" + strings.TrimPrefix(p, home)
	}
	if len(p) <= 40 {
		return p
	}
	parts := strings.Split(p, "/")
	if len(parts) > 2 {
		return "…/" + strings.Join(parts[len(parts)-2:], "/")
	}
	return p
}

// answerNote says what a permission answer did: "allowed: python3 hello.py".
func answerNote(prompt, ans string, approval bool) string {
	what := prompt
	if _, after, ok := strings.Cut(prompt, "wants to: "); ok {
		what = strings.TrimSuffix(strings.TrimSpace(after), ". Allow?")
	}
	if after, ok := strings.CutPrefix(what, "Allow "); ok { // "Allow bash? ls": "bash: ls"
		what = strings.Replace(after, "? ", ": ", 1)
	}
	what = ansi.Truncate(what, 80, "…")
	switch strings.ToLower(ans) {
	case "yes", "y", "allow", "allow_once":
		return "✓ allowed once: " + what
	case "always", "a", "allow_always":
		return "✓ allowed always: " + what
	case "no", "n", "deny":
		return "✗ denied: " + what
	}
	if approval { // typed text at a permission prompt refuses the call
		return "✗ denied: " + what + " · told the model: " + ansi.Truncate(ans, 80, "…")
	}
	return "answered " + ans + ": " + what
}
