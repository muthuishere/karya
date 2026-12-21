package ui

// Session UX (docs/specs/session-ux.md): named sessions with machine-wide
// uniqueness, keybindings, the custom status line, output styles. The hooks
// into Model are few on purpose: preUpdate/postUpdate around Update, keyHook
// at the top of handleKey, customStatus in statusLine.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/names"
	"github.com/muthuishere/karya/term/internal/wire"
)

// UX is the session-UX setup the binary loads (tests leave it empty: no
// keymap, no status command, no name registry).
type UX struct {
	// Name is -n/--name: claimed once the session id is known.
	Name string
	// Keys are the loaded keybindings (nil = built-in keys only);
	// Warnings are shown once at startup.
	Keys     *Keymap
	Warnings []string
	// Notes are shown once at startup (what --file staged).
	Notes []string
	// KeysPath is the keybindings file (/keybindings opens it).
	KeysPath string
	// SettingsPath is ~/.karya/tui.json, for statusLine ("" = off).
	SettingsPath string
	// Names turns on the machine-wide name registry.
	Names bool
	// Editor builds the external-editor command for a file (nil = $VISUAL,
	// $EDITOR, else vi / notepad).
	Editor func(path string) *exec.Cmd
}

// uxState is Model's session-UX state.
type uxState struct {
	claimed      string // the name this terminal holds in the registry
	pendingName  string // a name waiting for the session id
	pendingStyle string // an /output-style choice waiting for the session id
	quietStyle   bool   // the next output-style result only updates the footer
	style        string // the session's output style, as last reported

	chord     string    // first key of a chord in progress
	chordAt   time.Time // when it was pressed
	editorTmp string    // file the external editor is editing

	settingsPath string
	status       StatusLineSettings
	mtime        time.Time
	checked      time.Time
	statusGen    int
	statusOut    string
	lastPayload  []byte
	ws           *statusWS // git layout, read once
}

// LoadUX reads the machine's keybindings and settings paths for the binary.
func LoadUX(name string) UX {
	kp := KeybindingsPath()
	km, warns := LoadKeymap(kp)
	return UX{Name: name, Keys: km, Warnings: warns, KeysPath: kp, SettingsPath: TUISettingsPath(), Names: true}
}

func (m *Model) initUX() {
	m.ux.settingsPath = m.cfg.UX.SettingsPath
	for _, w := range m.cfg.UX.Warnings {
		m.tr.addErr(w + "  (/keybindings)")
	}
	for _, n := range m.cfg.UX.Notes {
		m.tr.addNote(n)
	}
	if n := names.Normalize(m.cfg.UX.Name); n != "" {
		m.sessName, m.ux.pendingName = n, n
		if m.cfg.UX.Names { // hold it from launch, so two terminals started with the same -n differ at once
			if res, err := names.Acquire(n, os.Getpid(), "", m.cfg.Dir); err == nil {
				m.ux.claimed, m.sessName, m.ux.pendingName = res.Name, res.Name, res.Name
				if res.Outcome == names.Yielded {
					m.tr.addNote(res.Message())
				}
			}
		}
	}
}

// preUpdate rewrites or consumes messages before the main update.
func (m *Model) preUpdate(msg tea.Msg) (tea.Msg, tea.Cmd, bool) {
	switch v := msg.(type) {
	case statusLineMsg:
		if v.gen == m.ux.statusGen {
			if v.err != nil && strings.TrimSpace(v.out) == "" {
				m.ux.statusOut = "" // fall back to the built-in footer
			} else {
				m.ux.statusOut = cleanStatus(v.out)
			}
		}
		return nil, nil, true
	case editorDone:
		return nil, tea.Batch(m.editorFinished(v), resetCursorShape), true
	case keysEdited:
		m.reloadKeys()
		return nil, resetCursorShape, true
	case InMsg:
		in, drop := m.uxIn(v.In)
		if drop {
			return nil, nil, true
		}
		return InMsg{In: in}, nil, false
	case InBatch:
		out := make(InBatch, 0, len(v))
		for _, in := range v {
			if in2, drop := m.uxIn(in); !drop {
				out = append(out, in2)
			}
		}
		return out, nil, false
	}
	return msg, nil, false
}

// uxIn handles results this file asked for.
func (m *Model) uxIn(in wire.In) (wire.In, bool) {
	r, ok := in.(wire.Result)
	if !ok {
		return in, false
	}
	switch r.Query {
	case "output-style":
		if !r.Error {
			first, _, _ := strings.Cut(r.Output, "\n")
			if n, ok := strings.CutPrefix(first, "output style: "); ok {
				m.ux.style = strings.TrimSpace(n)
			}
		}
		if m.ux.quietStyle {
			m.ux.quietStyle = false
			return in, true
		}
	case "rename":
		return in, !r.Error // recorded for the model; the terminal already said so
	case "sessions":
		if !r.Error {
			r.Output = annotateSessions(m.cfg.Dir, r.Output)
			return r, false
		}
	}
	return in, false
}

// annotateSessions adds each named session's name to the /sessions list.
func annotateSessions(dir, out string) string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		id, _, _ := strings.Cut(strings.TrimSpace(l), " ")
		if n := loadSessionName(dir, id); n != "" {
			lines[i] = l + "  — " + n
		}
	}
	return strings.Join(lines, "\n")
}

// postUpdate follows a session switch and keeps the status line current.
func (m *Model) postUpdate(prevSession string) tea.Cmd {
	if m.session != prevSession {
		m.sessionChanged(prevSession)
	}
	return m.statusRefresh()
}

// sessionChanged: the old session's name is released; a pending -n or a
// resumed session's saved name is claimed for the new one.
func (m *Model) sessionChanged(prev string) {
	if prev != "" {
		m.releaseName()
		m.sessName, m.ux.style = "", ""
	}
	if m.session == "" {
		return
	}
	if n := m.ux.pendingName; n != "" {
		m.ux.pendingName = ""
		m.claimName(n, false)
	} else if n := loadSessionName(m.cfg.Dir, m.session); n != "" {
		m.claimName(n, true) // a resumed session keeps its name
	}
	if s := m.ux.pendingStyle; s != "" {
		m.ux.pendingStyle = ""
		m.cfg.Send(wire.Query{Name: "output-style", Arg: s})
	} else if m.cfg.UX.SettingsPath != "" {
		m.ux.quietStyle = true // learn the default style for the footer
		m.cfg.Send(wire.Query{Name: "output-style"})
	}
}

// claimName names the session, unique among live sessions on this machine.
// quiet: a resumed session's own name, said only if it had to change.
func (m *Model) claimName(name string, quiet bool) {
	name = names.Normalize(name)
	if name == "" {
		return
	}
	if !m.cfg.UX.Names || m.session == "" {
		m.setName(name)
		if !quiet {
			m.tr.addNote("Session renamed to: " + name)
		}
		return
	}
	old := m.ux.claimed
	res, err := names.Acquire(name, os.Getpid(), m.session, m.cfg.Dir)
	if err != nil {
		m.tr.addErr("rename: " + err.Error())
		return
	}
	if old != "" && !strings.EqualFold(old, res.Name) {
		names.Release(old, os.Getpid())
	}
	m.ux.claimed = res.Name
	m.setName(res.Name)
	if !quiet || res.Outcome == names.Yielded { // a resumed session's unchanged name was recorded already
		m.cfg.Send(wire.Query{Name: "rename", Arg: res.Name})
		m.tr.addNote(res.Message())
	}
}

func (m *Model) releaseName() {
	if m.ux.claimed != "" {
		names.Release(m.ux.claimed, os.Getpid())
		m.ux.claimed = ""
	}
}

// ReleaseName gives the session's name back (the terminal is exiting).
func (m *Model) ReleaseName() { m.releaseName() }

// rename is /rename [name] (and /name): an empty name is made from the
// conversation's first prompt.
func rename(m *Model, arg string) tea.Cmd {
	arg = names.Normalize(arg)
	if arg == "" {
		arg = nameFromPrompts(m.hist)
		if arg == "" {
			m.tr.addOut("session name: " + map[bool]string{true: "(none yet)", false: m.sessName}[m.sessName == ""] + "  (/rename <name>)")
			return nil
		}
	}
	if m.session == "" {
		m.ux.pendingName, m.sessName = arg, arg
		m.tr.addNote("session will be named " + arg + " when it starts")
		return nil
	}
	m.claimName(arg, false)
	return nil
}

// nameFromPrompts: the first few words of the first real prompt.
func nameFromPrompts(hist []string) string {
	for _, h := range hist {
		if strings.HasPrefix(h, "/") && !strings.HasPrefix(h, "//") {
			continue
		}
		words := strings.Fields(strings.TrimPrefix(h, "/"))
		if len(words) > 5 {
			words = words[:5]
		}
		return ansi.Truncate(strings.Join(words, " "), 40, "")
	}
	return ""
}

// outputStyle is /output-style [style].
func outputStyleCmd(m *Model, arg string) tea.Cmd {
	if arg != "" && m.session == "" {
		m.ux.pendingStyle = arg
		m.tr.addNote("output style " + arg + " will be set when the session starts")
		return nil
	}
	m.cfg.Send(wire.Query{Name: "output-style", Arg: arg})
	return nil
}

// ---- keys ------------------------------------------------------------------

const chordWait = 1500 * time.Millisecond

// keyHook applies the keymap. It returns the key to handle (possibly an
// action's native key), or done when the keymap handled it.
func (m *Model) keyHook(k tea.KeyPressMsg) (tea.KeyPressMsg, bool, tea.Cmd) {
	km := m.cfg.UX.Keys
	if km == nil {
		return k, false, nil
	}
	ks := k.Keystroke()
	ctxs := []string{CtxGlobal}
	chat := m.pick == nil && m.focus == nil
	if chat {
		ctxs = []string{CtxChat, CtxGlobal}
		if m.menuLen() > 0 || func() bool { _, ok := m.slashPrefix(); return ok && m.ask == nil }() {
			ctxs = append([]string{CtxAutocomplete}, ctxs...)
		}
	}
	if m.ux.chord != "" {
		first := m.ux.chord
		m.ux.chord = ""
		if time.Since(m.ux.chordAt) < chordWait {
			if act, ok := km.lookup(ctxs, first+" "+ks); ok {
				return m.doAction(k, act)
			}
		}
	}
	if _, reservedKey := reserved[ks]; reservedKey {
		return k, false, nil
	}
	if act, ok := km.lookup(ctxs, ks); ok {
		return m.doAction(k, act)
	}
	if km.isPrefix(ctxs, ks) {
		m.ux.chord, m.ux.chordAt = ks, time.Now()
		return k, true, nil
	}
	return k, false, nil
}

func (m *Model) doAction(k tea.KeyPressMsg, act string) (tea.KeyPressMsg, bool, tea.Cmd) {
	if act == "" { // unbound: plain typing
		var cmd tea.Cmd
		m.comp, cmd = m.comp.Update(k)
		return k, true, cmd
	}
	if act == "chat:externalEditor" {
		if m.ask != nil {
			return k, false, nil
		}
		return k, true, m.openEditor()
	}
	a := actions[act]
	if a.native == "" {
		return k, true, nil
	}
	return keyMsg(a.native), false, nil
}

// ---- external editor ---------------------------------------------------------

type editorDone struct {
	path string
	err  error
}

type keysEdited struct{}

func editorCommand(path string) *exec.Cmd {
	ed := os.Getenv("VISUAL")
	if ed == "" {
		ed = os.Getenv("EDITOR")
	}
	if ed == "" {
		if runtime.GOOS == "windows" {
			ed = "notepad"
		} else {
			ed = "vi"
		}
	}
	f := strings.Fields(ed) // "code --wait" works
	return exec.Command(f[0], append(f[1:], path)...)
}

func (m *Model) editor(path string) *exec.Cmd {
	if m.cfg.UX.Editor != nil {
		return m.cfg.UX.Editor(path)
	}
	return editorCommand(path)
}

// openEditor writes the input to a temp file and opens it in the editor.
func (m *Model) openEditor() tea.Cmd {
	f, err := os.CreateTemp("", "karya-prompt-*.md")
	if err != nil {
		m.tr.addErr("editor: " + err.Error())
		return nil
	}
	f.WriteString(m.comp.Value())
	f.Close()
	m.ux.editorTmp = f.Name()
	p := f.Name()
	return tea.ExecProcess(m.editor(p), func(err error) tea.Msg { return editorDone{path: p, err: err} })
}

func (m *Model) editorFinished(d editorDone) tea.Cmd {
	defer os.Remove(d.path)
	m.ux.editorTmp = ""
	if d.err != nil {
		m.tr.addErr("editor: " + d.err.Error())
		return nil
	}
	b, err := os.ReadFile(d.path)
	if err != nil {
		m.tr.addErr("editor: " + err.Error())
		return nil
	}
	m.comp.SetValue(strings.TrimRight(string(b), "\n"))
	m.comp.CursorEnd()
	return nil
}

// keybindingsTemplate is written when /keybindings opens a missing file.
const keybindingsTemplate = `[
  {
    "context": "Chat",
    "bindings": {
      "ctrl+e": "chat:externalEditor"
    }
  }
]
`

// keybindingsCmd is /keybindings: show the effective bindings and open the
// file in the editor (created from a template if missing); reload on return.
func keybindingsCmd(m *Model, arg string) tea.Cmd {
	p := m.cfg.UX.KeysPath
	if p == "" {
		p = KeybindingsPath()
	}
	if km := m.cfg.UX.Keys; km != nil {
		m.tr.addOut("keybindings (" + p + ")\n" + strings.Join(km.Lines(), "\n") + "\n" + actionHelp())
	}
	if strings.TrimSpace(arg) == "show" {
		return nil
	}
	if _, err := os.Stat(p); os.IsNotExist(err) {
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(keybindingsTemplate), 0o600); err != nil {
			m.tr.addErr("keybindings: " + err.Error())
			return nil
		}
	}
	return tea.ExecProcess(m.editor(p), func(error) tea.Msg { return keysEdited{} })
}

func actionHelp() string {
	var b strings.Builder
	b.WriteString("actions:")
	for _, c := range []string{CtxGlobal, CtxChat, CtxAutocomplete} {
		var as []string
		for name, a := range actions {
			if a.ctx == c {
				as = append(as, name)
			}
		}
		sort.Strings(as)
		fmt.Fprintf(&b, "\n  %s: %s", c, strings.Join(as, ", "))
	}
	return b.String()
}

func (m *Model) reloadKeys() {
	p := m.cfg.UX.KeysPath
	if p == "" {
		return
	}
	km, warns := LoadKeymap(p)
	m.cfg.UX.Keys = km
	for _, w := range warns {
		m.tr.addErr(w)
	}
	if len(warns) == 0 {
		m.tr.addNote("keybindings reloaded")
	}
}
