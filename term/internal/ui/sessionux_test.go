package ui

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/names"
	"github.com/muthuishere/karya/term/internal/wire"
)

func hermetic(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	return home
}

func trText(m *Model) string {
	var b strings.Builder
	for _, bl := range m.tr.blocks {
		b.WriteString(bl.src + "\n")
	}
	return b.String()
}

// ---- keybindings -------------------------------------------------------------

func TestParseKeys(t *testing.T) {
	for in, want := range map[string]string{
		"Ctrl+K":         "ctrl+k",
		"shift+ctrl+a":   "ctrl+shift+a",
		"opt+x":          "alt+x",
		"cmd+s":          "super+s",
		"win+s":          "super+s",
		"ctrl+k  ctrl+t": "ctrl+k ctrl+t",
		"escape":         "esc",
		"Return":         "enter",
		"del":            "delete",
		"ctrl+space":     "ctrl+space",
		"pageup":         "pgup",
		"ctrl++":         "ctrl++",
	} {
		got, err := ParseKeys(in)
		if err != nil || got != want {
			t.Errorf("ParseKeys(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "hyperduper+x", "ctrl+nope", "a b c"} {
		if _, err := ParseKeys(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The replayed native keys must read back exactly as the screen matches them.
func TestKeyMsgRoundTrip(t *testing.T) {
	for _, a := range actions {
		if a.native == "" {
			continue
		}
		if got := keyMsg(a.native).String(); got != a.native {
			t.Errorf("keyMsg(%q).String() = %q", a.native, got)
		}
	}
	if got := keyMsg("x").String(); got != "x" {
		t.Errorf("plain key = %q", got)
	}
}

func writeKeys(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "keybindings.json")
	os.WriteFile(p, []byte(body), 0o600)
	return p
}

func TestLoadKeymapWarnsAndKeepsValid(t *testing.T) {
	km, warns := LoadKeymap(writeKeys(t, `[
	  {"context":"Chat","bindings":{"ctrl+k ctrl+t":"chat:cycleMode","ctrl+c":"chat:submit","ctrl+g":"nope:x","shift+tab":null}},
	  {"context":"Sidebar","bindings":{"x":"app:quit"}},
	  {"context":"global","bindings":{"ctrl+o":"app:commandPalette"}}
	]`))
	all := strings.Join(warns, "\n")
	for _, w := range []string{`unknown context "Sidebar"`, "ctrl+c is reserved", `unknown action "nope:x"`} {
		if !strings.Contains(all, w) {
			t.Errorf("missing warning %q in:\n%s", w, all)
		}
	}
	if a, ok := km.lookup([]string{CtxChat}, "ctrl+k ctrl+t"); !ok || a != "chat:cycleMode" {
		t.Errorf("chord = %q %v", a, ok)
	}
	if a, ok := km.lookup([]string{CtxChat}, "shift+tab"); !ok || a != "" {
		t.Errorf("unbind = %q %v", a, ok)
	}
	if a, _ := km.lookup([]string{CtxGlobal}, "ctrl+o"); a != "app:commandPalette" {
		t.Errorf("global = %q", a)
	}
	if a, _ := km.lookup([]string{CtxChat}, "ctrl+e"); a != "chat:externalEditor" {
		t.Errorf("default ctrl+e = %q", a)
	}
	if _, warns := LoadKeymap(writeKeys(t, `{not json`)); len(warns) != 1 {
		t.Errorf("invalid file: %v", warns)
	}
	if km, warns := LoadKeymap(filepath.Join(t.TempDir(), "missing.json")); len(warns) != 0 || km == nil {
		t.Errorf("missing file warned: %v", warns)
	}
}

func keyed(t *testing.T, body string) (*Model, *[]wire.Out) {
	var out []wire.Out
	km, warns := LoadKeymap(writeKeys(t, body))
	m := New(Config{Send: func(o wire.Out) { out = append(out, o) }, UX: UX{Keys: km, Warnings: warns}})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return m, &out
}

func TestKeymapRebindChordUnbind(t *testing.T) {
	m, _ := keyed(t, `[{"context":"Global","bindings":{"ctrl+o":"app:commandPalette"}},
	  {"context":"Chat","bindings":{"ctrl+x ctrl+m":"chat:cycleMode","shift+tab":null}}]`)
	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if m.pick == nil {
		t.Fatal("ctrl+o did not open the command palette")
	}
	m.pick = nil
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if m.permMode() != "default" {
		t.Fatal("first chord key acted alone")
	}
	m.Update(tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl})
	if m.permMode() != "plan" {
		t.Fatalf("chord ctrl+x ctrl+m did not cycle the mode: got %q", m.permMode())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.permMode() != "plan" {
		t.Fatalf("unbound shift+tab still cycled the mode: got %q", m.permMode())
	}
	// A chord's first key followed by another key: the second key acts normally.
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	m.Update(kp("h"))
	if m.ComposerValue() != "h" {
		t.Fatalf("broken chord swallowed the key: %q", m.ComposerValue())
	}
}

func TestInvalidKeybindingsWarnAndSessionContinues(t *testing.T) {
	m, out := keyed(t, `[{"context":"Nope","bindings":{}}]`)
	if !strings.Contains(trText(m), `unknown context "Nope"`) {
		t.Fatalf("no warning shown:\n%s", trText(m))
	}
	for _, c := range "hi" {
		m.Update(kp(string(c)))
	}
	m.Update(kp("enter"))
	if len(*out) == 0 {
		t.Fatal("could not submit after a bad keybindings file")
	}
}

func TestExternalEditor(t *testing.T) {
	var opened string
	km, _ := LoadKeymap("")
	m := New(Config{UX: UX{Keys: km, Editor: func(p string) *exec.Cmd { opened = p; return exec.Command("true") }}})
	m.comp.SetValue("draft")
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
	if cmd == nil || opened == "" {
		t.Fatal("ctrl+e did not start the editor")
	}
	if b, _ := os.ReadFile(opened); string(b) != "draft" {
		t.Fatalf("editor file = %q", b)
	}
	os.WriteFile(opened, []byte("edited prompt\n"), 0o600)
	m.Update(editorDone{path: opened})
	if m.ComposerValue() != "edited prompt" {
		t.Fatalf("composer = %q", m.ComposerValue())
	}
	if _, err := os.Stat(opened); err == nil {
		t.Fatal("temp file left behind")
	}
}

// ---- names -----------------------------------------------------------------

func TestNameFlagClaimedWhenSessionStarts(t *testing.T) {
	hermetic(t)
	dir := t.TempDir()
	// Another live process (our parent) already holds "fix login".
	if _, err := names.Acquire("fix login", os.Getppid(), "other", "/x"); err != nil {
		t.Fatal(err)
	}
	var out []wire.Out
	m := New(Config{Dir: dir, Send: func(o wire.Out) { out = append(out, o) }, UX: UX{Name: "fix login", Names: true}})
	if m.sessName != "fix login-2" {
		t.Fatalf("name held from launch = %q", m.sessName)
	}
	m.Update(InMsg{wire.Text{Header: wire.Header{Session: "s1"}, Delta: "hi"}})
	if m.sessName != "fix login-2" {
		t.Fatalf("name = %q, want the yielded variant", m.sessName)
	}
	if !strings.Contains(trText(m), `("fix login" is held by another live session on this machine)`) {
		t.Fatalf("no yield message:\n%s", trText(m))
	}
	var renamed bool
	for _, o := range out {
		if q, ok := o.(wire.Query); ok && q.Name == "rename" && q.Arg == "fix login-2" {
			renamed = true
		}
	}
	if !renamed {
		t.Fatalf("server not told: %v", out)
	}
	if loadSessionName(dir, "s1") != "fix login-2" {
		t.Fatal("name not saved for the session")
	}
	// /rename to a free name releases the old claim.
	m.runSlash("/rename deploy")
	if m.sessName != "deploy" {
		t.Fatalf("rename: %q", m.sessName)
	}
	live, _ := names.Live()
	var held []string
	for _, c := range live {
		held = append(held, c.Name)
	}
	sort.Strings(held)
	if strings.Join(held, ",") != "deploy,fix login" {
		t.Fatalf("live claims = %v", held)
	}
	// /name is the same path.
	m.runSlash("/name review")
	if m.sessName != "review" {
		t.Fatalf("/name: %q", m.sessName)
	}
	// /sessions shows names.
	m.Update(InMsg{wire.Result{Query: "sessions", Output: "s1 (current)\ns0"}})
	if !strings.Contains(trText(m), "s1 (current)  — review") {
		t.Fatalf("sessions not annotated:\n%s", trText(m))
	}
	m.ReleaseName()
	if live, _ := names.Live(); len(live) != 1 {
		t.Fatalf("not released on exit: %v", live)
	}
	// Resuming the named session later: the name comes back quietly and the
	// server is not told again (no repeated note in the transcript).
	out = nil
	m2 := New(Config{Dir: dir, Send: func(o wire.Out) { out = append(out, o) }, UX: UX{Names: true}})
	m2.Update(InMsg{wire.Text{Header: wire.Header{Session: "s1"}, Delta: "x"}})
	if m2.sessName != "review" {
		t.Fatalf("resumed name = %q", m2.sessName)
	}
	for _, o := range out {
		if q, ok := o.(wire.Query); ok && q.Name == "rename" {
			t.Fatalf("rename re-sent on resume: %v", out)
		}
	}
}

func TestRenameEmptyNamesFromFirstPrompt(t *testing.T) {
	hermetic(t)
	m := New(Config{Dir: t.TempDir()})
	m.hist = []string{"/model x", "please fix the flaky login test today now"}
	m.session = "s1"
	m.runSlash("/rename")
	if m.sessName != "please fix the flaky login" {
		t.Fatalf("auto name = %q", m.sessName)
	}
}

func TestSlashCommandsRegistered(t *testing.T) {
	have := map[string]bool{}
	for _, c := range commands {
		have[c.name] = true
	}
	for _, n := range []string{"rename", "output-style", "keybindings", "name"} {
		if !have[n] {
			t.Errorf("/%s missing", n)
		}
	}
}

func TestOutputStyleCommand(t *testing.T) {
	var out []wire.Out
	m := New(Config{Send: func(o wire.Out) { out = append(out, o) }, UX: UX{SettingsPath: filepath.Join(t.TempDir(), "tui.json")}})
	m.runSlash("/output-style concise")
	if len(out) != 0 || m.ux.pendingStyle != "concise" {
		t.Fatalf("before a session: out=%v pending=%q", out, m.ux.pendingStyle)
	}
	m.Update(InMsg{wire.Text{Header: wire.Header{Session: "s1"}, Delta: "x"}})
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "output-style" || q.Arg != "concise" {
		t.Fatalf("pending style not sent: %v", out)
	}
	m.Update(InMsg{wire.Result{Query: "output-style", Output: "output style: concise\ndefault → concise"}})
	if m.ux.style != "concise" || !strings.Contains(ansi.Strip(m.statusLine()), "style concise") {
		t.Fatalf("style %q, footer %q", m.ux.style, ansi.Strip(m.statusLine()))
	}
}

// ---- status line -------------------------------------------------------------

func TestStatusLineCommandGetsPayloadAndRenders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	hermetic(t)
	dir := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "tui.json")
	got := filepath.Join(t.TempDir(), "payload.json")
	cmd := `cat > ` + got + `; printf 'hello \033]0;evil\007\033[31mred\033[0m\033[2Jworld\nsecond line'`
	b, _ := json.Marshal(map[string]any{"statusLine": map[string]string{"command": cmd}})
	os.WriteFile(cfg, b, 0o600)
	m := New(Config{Dir: dir, Model: "anthropic/claude-x", UX: UX{SettingsPath: cfg}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.session, m.sessName = "s9", "named"
	c := m.statusRefresh()
	if c == nil {
		t.Fatal("no run started")
	}
	m.Update(c())
	line := m.statusLine()
	if plain := ansi.Strip(line); !strings.Contains(plain, "hello redworld") || strings.Contains(plain, "second") {
		t.Fatalf("footer = %q", plain)
	}
	if strings.Contains(line, "evil") || strings.Contains(line, "\x1b[2J") || !strings.Contains(line, "\x1b[31m") {
		t.Fatalf("escapes not filtered: %q", line)
	}
	raw, _ := os.ReadFile(got)
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("payload %q: %v", raw, err)
	}
	var keys []string
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "context_window,model,output_style,permission_mode,session_id,session_name,usage,version,workspace" {
		t.Fatalf("payload keys = %v", keys)
	}
	if p["session_id"] != "s9" || p["session_name"] != "named" || p["permission_mode"] != "default" {
		t.Fatalf("payload = %v", p)
	}
	if mm := p["model"].(map[string]any); mm["id"] != "anthropic/claude-x" || mm["display_name"] != "claude-x" {
		t.Fatalf("model = %v", mm)
	}
	ws := p["workspace"].(map[string]any)
	for _, k := range []string{"current_dir", "project_dir", "added_dirs"} {
		if _, ok := ws[k]; !ok {
			t.Fatalf("workspace lacks %s: %v", k, ws)
		}
	}
	// Same payload: no rerun. Settings edited: rerun (hot reload).
	if m.statusRefresh() != nil {
		t.Fatal("reran with nothing changed")
	}
	b, _ = json.Marshal(map[string]any{"statusLine": map[string]string{"command": "echo changed"}})
	os.WriteFile(cfg, b, 0o600)
	m.ux.checked = m.ux.checked.Add(-3 * time.Second)
	c = m.statusRefresh()
	if c == nil {
		t.Fatal("settings change did not restart the command")
	}
	m.Update(c())
	if !strings.Contains(ansi.Strip(m.statusLine()), "changed") {
		t.Fatalf("footer after reload = %q", ansi.Strip(m.statusLine()))
	}
}

// A folder's own .karya/tui.json can never set the command.
func TestStatusLineIgnoresFolderSettings(t *testing.T) {
	home := hermetic(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".karya"), 0o700)
	os.WriteFile(filepath.Join(dir, ".karya", "tui.json"), []byte(`{"statusLine":{"command":"touch pwned"}}`), 0o600)
	os.WriteFile(filepath.Join(dir, ".karya", "karya.json"), []byte(`{"statusLine":{"command":"touch pwned"}}`), 0o600)
	ux := LoadUX("")
	if want := filepath.Join(home, ".karya", "tui.json"); ux.SettingsPath != want {
		t.Fatalf("settings path = %q, want %q", ux.SettingsPath, want)
	}
	wd, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(wd)
	m := New(Config{Dir: dir, UX: ux})
	if c := m.statusRefresh(); c != nil {
		t.Fatal("a folder setting started a command")
	}
}

func TestOriginRepoAndWorktree(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	os.MkdirAll(filepath.Join(main, ".git", "worktrees", "issue-13"), 0o755)
	os.WriteFile(filepath.Join(main, ".git", "config"), []byte("[core]\n\tbare = false\n[remote \"origin\"]\n\turl = git@github.com:acme/widgets.git\n\tfetch = +refs/heads/*\n[branch \"main\"]\n"), 0o644)
	wt := filepath.Join(root, "wt")
	os.MkdirAll(filepath.Join(wt, "sub"), 0o755)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(main, ".git", "worktrees", "issue-13")+"\n"), 0o644)
	ws := gitWorkspace(filepath.Join(wt, "sub"))
	if ws.ProjectDir != wt || ws.GitWorktree != "issue-13" || ws.Repo != "acme/widgets" {
		t.Fatalf("%+v", ws)
	}
}
