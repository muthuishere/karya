package ui

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

func ctrl(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl} }

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// ---- keybindings ------------------------------------------------------------

// ctrl+c is reserved anywhere in a chord: "ctrl+k ctrl+c" is refused, and
// ctrl+c after ctrl+k still quits.
func TestReservedKeyInChordSecondPosition(t *testing.T) {
	km, warns := LoadKeymap(writeKeys(t, `[{"context":"Chat","bindings":{"ctrl+k ctrl+c":"chat:cycleMode","ctrl+k ctrl+z":"chat:cycleMode","ctrl+k ctrl+t":"chat:cycleMode"}}]`))
	all := strings.Join(warns, "\n")
	if !strings.Contains(all, "ctrl+c is reserved") || !strings.Contains(all, "ctrl+z is reserved") {
		t.Fatalf("warnings %q", all)
	}
	m := New(Config{UX: UX{Keys: km}})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.Update(ctrl('k'))
	_, cmd := m.Update(ctrl('c'))
	if m.bypass || !isQuit(cmd) {
		t.Fatalf("ctrl+k ctrl+c: bypass %v quit %v", m.bypass, isQuit(cmd))
	}
}

// Every way a file can be wrong is one warning, and the rest still loads.
func TestKeymapFileProblems(t *testing.T) {
	cases := map[string]string{
		`{"context":"Chat"}`: "not a valid file",
		`[{"context":"Chat","bindings":{"hyper+x":"chat:submit"}}]`:        `unknown modifier "hyper"`,
		`[{"context":"Chat","bindings":{"a b c":"chat:submit"}}]`:          "two keys at most",
		`[{"context":"Chat","bindings":{"ctrl+nope":"chat:submit"}}]`:      `unknown key "nope"`,
		`[{"context":"Chat","bindings":{"ctrl+g":"autocomplete:accept"}}]`: "belongs to Autocomplete",
		`[{"context":"Autocomplete","bindings":{"ctrl+g":"chat:submit"}}]`: "belongs to Chat",
		`[{"context":"","bindings":{"x":"app:quit"}}]`:                     `unknown context ""`,
		`[{"context":"Chat","bindings":{"ctrl+z":null}}]`:                  "ctrl+z is reserved",
	}
	for body, want := range cases {
		km, warns := LoadKeymap(writeKeys(t, body))
		if km == nil || len(warns) != 1 || !strings.Contains(warns[0], want) || !strings.HasPrefix(warns[0], "keybindings: ") {
			t.Errorf("%s: warnings %q, want one with %q", body, warns, want)
		}
		if a, _ := km.lookup([]string{CtxChat}, "ctrl+e"); a != "chat:externalEditor" {
			t.Errorf("%s: defaults lost", body)
		}
	}
	// A Global action may be bound in any context; any action in Global.
	km, warns := LoadKeymap(writeKeys(t, `[{"context":"Chat","bindings":{"ctrl+t":"app:commandPalette"}},{"context":"Global","bindings":{"ctrl+y":"chat:cycleMode"}}]`))
	if len(warns) != 0 {
		t.Fatalf("warns %v", warns)
	}
	if a, _ := km.lookup([]string{CtxChat}, "ctrl+t"); a != "app:commandPalette" {
		t.Fatal("global action in chat")
	}
	// An unreadable path (a directory) warns.
	if _, warns := LoadKeymap(t.TempDir()); len(warns) != 1 {
		t.Fatalf("directory: %v", warns)
	}
	// Empty array and empty path: no warnings.
	if _, warns := LoadKeymap(writeKeys(t, `[]`)); len(warns) != 0 {
		t.Fatalf("empty: %v", warns)
	}
	if _, warns := LoadKeymap(""); len(warns) != 0 {
		t.Fatalf("no path: %v", warns)
	}
}

// Unbinding ctrl+e in Chat (null) turns the external editor off: the key
// reaches the input as editing.
func TestUnbindExternalEditor(t *testing.T) {
	opened := false
	km, _ := LoadKeymap(writeKeys(t, `[{"context":"Chat","bindings":{"ctrl+e":null}}]`))
	m := New(Config{UX: UX{Keys: km, Editor: func(string) *exec.Cmd { opened = true; return exec.Command("true") }}})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	typeIn(m, "abc")
	m.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	m.Update(ctrl('e'))
	typeIn(m, "!")
	if opened || m.ComposerValue() != "abc!" {
		t.Fatalf("opened %v, composer %q", opened, m.ComposerValue())
	}
}

// A Global binding unbound (ctrl+p null) no longer opens the palette; the
// Autocomplete context applies only while a command is being typed.
func TestContextsApplyWhereTheyShould(t *testing.T) {
	m, _ := keyed(t, `[{"context":"Global","bindings":{"ctrl+p":null}},
	  {"context":"Autocomplete","bindings":{"ctrl+n":"autocomplete:next"}},
	  {"context":"Chat","bindings":{"ctrl+t":"chat:cycleMode"}}]`)
	m.Update(ctrl('p'))
	if m.pick != nil {
		t.Fatal("unbound ctrl+p opened the palette")
	}
	typeIn(m, "/")
	m.Update(ctrl('n'))
	if m.sugAt != 1 {
		t.Fatalf("autocomplete:next sugAt=%d", m.sugAt)
	}
	m.comp.Reset()
	typeIn(m, "plain")
	m.Update(ctrl('n')) // not autocompleting: falls to the input
	if m.sugAt != 1 || m.ComposerValue() != "plain" {
		t.Fatalf("ctrl+n outside autocomplete: %d %q", m.sugAt, m.ComposerValue())
	}
	// A Chat binding does not apply while a picker owns the keys.
	m.pick = commandPicker()
	m.Update(ctrl('t'))
	if m.bypass {
		t.Fatal("chat binding fired in the picker")
	}
}

// A chord whose first key waited too long: the second key acts alone.
func TestChordTimesOut(t *testing.T) {
	m, _ := keyed(t, `[{"context":"Chat","bindings":{"ctrl+x ctrl+t":"chat:cycleMode"}}]`)
	m.Update(ctrl('x'))
	m.ux.chordAt = time.Now().Add(-2 * chordWait)
	m.Update(ctrl('t'))
	if m.permMode() != "default" {
		t.Fatal("expired chord fired")
	}
	m.Update(ctrl('x'))
	m.Update(ctrl('t'))
	if m.permMode() != "plan" {
		t.Fatalf("chord did not fire: mode=%q", m.permMode())
	}
}

// The external editor in an ask is not opened (the key is the input's);
// an editor error keeps the draft; the tmp file is removed.
func TestExternalEditorAskAndError(t *testing.T) {
	opened := 0
	km, _ := LoadKeymap("")
	m := New(Config{UX: UX{Keys: km, Editor: func(string) *exec.Cmd { opened++; return exec.Command("true") }}})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.Update(InMsg{wire.Ask{ID: "1", Prompt: "?"}})
	m.Update(ctrl('e'))
	if opened != 0 {
		t.Fatal("editor opened during an ask")
	}
	m.ask = nil
	m.comp.SetValue("draft 🙂")
	m.Update(ctrl('e'))
	if opened != 1 || m.ux.editorTmp == "" {
		t.Fatal("editor not opened")
	}
	tmp := m.ux.editorTmp
	m.Update(editorDone{path: tmp, err: errors.New("exit status 1")})
	if m.ComposerValue() != "draft 🙂" || !strings.Contains(trText(m), "editor: exit status 1") {
		t.Fatalf("composer %q\n%s", m.ComposerValue(), trText(m))
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Fatal("tmp left after error")
	}
	// A multi-line edit comes back multi-line, trailing newlines trimmed.
	m.Update(ctrl('e'))
	os.WriteFile(m.ux.editorTmp, []byte("line one\nline two\n\n\n"), 0o600)
	m.Update(editorDone{path: m.ux.editorTmp})
	if m.ComposerValue() != "line one\nline two" {
		t.Fatalf("composer %q", m.ComposerValue())
	}
}

// $VISUAL wins over $EDITOR; arguments in it are kept.
func TestEditorCommandFromEnv(t *testing.T) {
	t.Setenv("VISUAL", "code --wait")
	t.Setenv("EDITOR", "nano")
	c := editorCommand("/tmp/x.md")
	if strings.Join(c.Args, " ") != "code --wait /tmp/x.md" {
		t.Fatalf("args %v", c.Args)
	}
	t.Setenv("VISUAL", "")
	if c := editorCommand("/tmp/x.md"); strings.Join(c.Args, " ") != "nano /tmp/x.md" {
		t.Fatalf("args %v", c.Args)
	}
}

// /keybindings show prints and creates nothing; without show it writes the
// template (which loads cleanly) and returns the editor command; the
// reload after the editor reports warnings or success.
func TestKeybindingsCommandAndReload(t *testing.T) {
	hermetic(t)
	p := filepath.Join(t.TempDir(), "k", "keybindings.json")
	km, _ := LoadKeymap(p)
	m := New(Config{UX: UX{Keys: km, KeysPath: p, Editor: func(string) *exec.Cmd { return exec.Command("true") }}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.runSlash("/keybindings show")
	if _, err := os.Stat(p); err == nil || !strings.Contains(trText(m), "chat:externalEditor") {
		t.Fatalf("show created the file or printed nothing:\n%s", trText(m))
	}
	if _, cmd := m.runSlash("/keybindings"); cmd == nil {
		t.Fatal("no editor command")
	}
	if _, warns := LoadKeymap(p); len(warns) != 0 {
		t.Fatalf("template warns: %v", warns)
	}
	os.WriteFile(p, []byte(`[{"context":"Chat","bindings":{"ctrl+t":"chat:cycleMode"}}]`), 0o600)
	m.Update(keysEdited{})
	if !strings.Contains(trText(m), "keybindings reloaded") {
		t.Fatal("no reload note")
	}
	m.Update(ctrl('t'))
	if m.permMode() != "plan" {
		t.Fatalf("reloaded binding inactive: mode=%q", m.permMode())
	}
	os.WriteFile(p, []byte(`nope`), 0o600)
	m.Update(keysEdited{})
	if !strings.Contains(trText(m), "not a valid file") {
		t.Fatal("reload warning missing")
	}
}

// ---- status line -------------------------------------------------------------

func writeStatus(t *testing.T, cmd string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tui.json")
	b, _ := json.Marshal(map[string]any{"statusLine": map[string]string{"command": cmd}})
	os.WriteFile(p, b, 0o600)
	return p
}

func runStatus(t *testing.T, m *Model) {
	t.Helper()
	c := m.statusRefresh()
	if c == nil {
		t.Fatal("no run started")
	}
	m.Update(c())
}

// The output is cleaned: first line, colour kept, other escapes, tabs and
// control bytes gone.
func TestCleanStatus(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                       "plain",
		"a\r\nb":                      "a",
		"\x1b[38;5;208morange\x1b[0m": "\x1b[38;5;208morange\x1b[0m",
		"\x1b[38:2:1:2:3mtc\x1b[m":    "\x1b[38:2:1:2:3mtc\x1b[m",
		"\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\": "link",
		"up\x1b[2Aleft\x1b[10D":                    "upleft",
		"bell\x07 bs\x08":                          "bell bs",
		"trailing   ":                              "trailing",
		"\x1bcreset":                               "creset", // RIS: the ESC is gone, the letter is harmless
		"日本 🙂 \x1b[1mbold\x1b[22m":                 "日本 🙂 \x1b[1mbold\x1b[22m",
	} {
		if got := cleanStatus(in); got != want {
			t.Errorf("cleanStatus(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanStatus("a\tb"); strings.Contains(got, "\t") {
		t.Errorf("tab kept: %q", got)
	}
}

// Leading blank line or empty output: the built-in footer stays; a failing
// command that printed something still shows it; a stale run is dropped.
func TestStatusLineFallbacks(t *testing.T) {
	hermetic(t)
	m, _ := newM(t, Config{Dir: t.TempDir(), UX: UX{SettingsPath: writeStatus(t, "x")}}, 100, 24)
	m.statusRefresh()
	gen := m.ux.statusGen
	m.Update(statusLineMsg{gen: gen, out: "\nsecond"})
	if !strings.Contains(footer(m), "ctrl+p commands") {
		t.Fatalf("empty first line replaced the footer: %q", footer(m))
	}
	m.Update(statusLineMsg{gen: gen, out: "partial", err: errors.New("exit 1")})
	if !strings.Contains(footer(m), "partial") {
		t.Fatalf("failing command's output dropped: %q", footer(m))
	}
	m.Update(statusLineMsg{gen: gen, out: "", err: errors.New("exit 1")})
	if !strings.Contains(footer(m), "ctrl+p commands") {
		t.Fatalf("failure without output: %q", footer(m))
	}
	m.Update(statusLineMsg{gen: gen - 1, out: "stale"})
	if strings.Contains(footer(m), "stale") {
		t.Fatal("stale run shown")
	}
}

// Long and wide output is cut to the terminal and padded to it exactly.
func TestStatusLineWidth(t *testing.T) {
	hermetic(t)
	for _, w := range []int{10, 24, 80, 200} {
		m, _ := newM(t, Config{Dir: t.TempDir(), UX: UX{SettingsPath: writeStatus(t, "x")}}, w, 24)
		m.ux.status.Command = "x"
		m.ux.statusOut = "\x1b[31m" + strings.Repeat("宽🙂", 100) + "\x1b[0m"
		f := m.statusLine()
		if got := ansi.StringWidth(f); got > w {
			t.Fatalf("width %d: footer %d", w, got)
		}
		if w >= 24 && ansi.StringWidth(f) < w-1 {
			t.Fatalf("width %d: footer only %d", w, ansi.StringWidth(f))
		}
	}
}

// Settings removed or broken: the command stops and the footer returns.
func TestStatusLineSettingsRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	hermetic(t)
	p := writeStatus(t, "echo custom")
	m, _ := newM(t, Config{Dir: t.TempDir(), UX: UX{SettingsPath: p}}, 100, 24)
	m.ux.lastPayload = nil // the resize already started one run
	runStatus(t, m)
	if !strings.Contains(footer(m), "custom") {
		t.Fatalf("footer %q", footer(m))
	}
	os.WriteFile(p, []byte(`{"statusLine": {"command": "  "}}`), 0o600)
	m.ux.checked = time.Time{}
	if m.statusRefresh() != nil || strings.Contains(footer(m), "custom") {
		t.Fatalf("blank command still runs/shows: %q", footer(m))
	}
	os.WriteFile(p, []byte(`{not json`), 0o600)
	m.ux.checked = time.Time{}
	if m.statusRefresh() != nil {
		t.Fatal("broken file ran a command")
	}
	os.Remove(p)
	m.ux.checked = time.Time{}
	if m.statusRefresh() != nil || !strings.Contains(footer(m), "ctrl+p commands") {
		t.Fatal("removed file")
	}
}

// The payload changes rerun the command: mode, model, context, name, style.
func TestStatusLineRerunsOnPayloadChange(t *testing.T) {
	hermetic(t)
	m, _ := newM(t, Config{Dir: t.TempDir(), Model: "a/b", UX: UX{SettingsPath: writeStatus(t, "x")}}, 100, 24)
	if m.ux.statusGen != 1 {
		t.Fatalf("the first update should start one run, gen %d", m.ux.statusGen)
	}
	if m.statusRefresh() != nil {
		t.Fatal("rerun without change")
	}
	changes := []func(){
		func() { m.bypass = true },
		func() { m.usage.Model = "c/d" },
		func() { m.usage.Context = 10 },
		func() { m.sessName = "n" },
		func() { m.ux.style = "concise" },
		func() { m.session = "s" },
	}
	for i, ch := range changes {
		ch()
		if m.statusRefresh() == nil {
			t.Fatalf("change %d did not rerun", i)
		}
	}
	var p statusPayload
	json.Unmarshal(m.ux.lastPayload, &p)
	if p.PermissionMode != "bypass" || p.Model.DisplayName != "d" || p.OutputStyle.Name != "concise" || p.ContextWindow.Percent != 0 {
		t.Fatalf("payload %+v", p)
	}
	m.usage.Window = 40
	m.statusRefresh()
	json.Unmarshal(m.ux.lastPayload, &p)
	if p.ContextWindow.Percent != 25 || p.ContextWindow.Size != 40 {
		t.Fatalf("percent %+v", p.ContextWindow)
	}
}

// A command that never finishes, or leaves a child holding its output, is
// cut off near the timeout: the screen never waits on it.
func TestStatusLineHangTimesOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	old := statusTimeout
	statusTimeout = 300 * time.Millisecond
	t.Cleanup(func() { statusTimeout = old })
	for _, cmd := range []string{"sleep 20", "sleep 20; echo late", "echo early; sleep 20 & wait"} {
		start := time.Now()
		msg := runStatusLine(cmd, t.TempDir(), []byte("{}"), 1)().(statusLineMsg)
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("%q took %v", cmd, d)
		}
		if msg.err == nil {
			t.Fatalf("%q: no error after timeout", cmd)
		}
	}
}

// The command runs in the session's folder and sees ~ expanded by the shell.
func TestStatusLineRunsInFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	dir := t.TempDir()
	msg := runStatusLine("pwd", dir, nil, 1)().(statusLineMsg)
	got, _ := filepath.EvalSymlinks(strings.TrimSpace(msg.out))
	want, _ := filepath.EvalSymlinks(dir)
	if got != want {
		t.Fatalf("pwd %q want %q", got, want)
	}
}

// The --worktree session's worktree reaches the payload (spec:
// worktree-sessions.md "Status-line payload exposes workspace.git_worktree").
func TestStatusPayloadWorktreeFromGitFiles(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	os.MkdirAll(filepath.Join(main, ".git", "worktrees", "pr-12"), 0o755)
	os.WriteFile(filepath.Join(main, ".git", "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/acme/widgets\n"), 0o644)
	wt := filepath.Join(root, "main-wt-pr-12")
	os.MkdirAll(wt, 0o755)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../main/.git/worktrees/pr-12\n"), 0o644)
	m := New(Config{Dir: wt, Worktree: &WorktreeInfo{Name: "pr-12", Path: wt, Branch: "pr-12"}})
	p := m.statusPayload()
	if p.Workspace.GitWorktree == "" || p.Workspace.Repo != "acme/widgets" || p.Workspace.ProjectDir != wt {
		t.Fatalf("workspace %+v", p.Workspace)
	}
}

// originRepo copes with the URL forms git writes.
func TestOriginRepoForms(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:acme/widgets.git":       "acme/widgets",
		"https://github.com/acme/widgets.git/":  "acme/widgets",
		"ssh://git@host:22/acme/widgets":        "acme/widgets",
		"https://gitlab.com/group/sub/proj.git": "sub/proj",
		"widgets":                               "",
	} {
		p := filepath.Join(t.TempDir(), "config")
		os.WriteFile(p, []byte("[remote \"upstream\"]\n\turl = x/y\n[remote \"origin\"]\n\turl = "+url+"\n[branch \"main\"]\n\tremote = origin\n"), 0o644)
		if got := originRepo(p); got != want {
			t.Errorf("originRepo(%q) = %q want %q", url, got, want)
		}
	}
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("[remote \"upstream\"]\n\turl = git@h:a/b.git\n"), 0o644)
	if got := originRepo(p); got != "" {
		t.Errorf("no origin: %q", got)
	}
}
