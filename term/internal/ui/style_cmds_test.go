package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

// The default style is learned quietly at session start (nothing printed);
// "default" shows nothing in the footer; a style change made elsewhere
// reaches it; a new session forgets the old style.
func TestOutputStyleFooterLifecycle(t *testing.T) {
	hermetic(t)
	m, r := newM(t, Config{UX: UX{SettingsPath: t.TempDir() + "/tui.json"}}, 160, 30)
	startSession(m, "s1")
	if q := r.queries("output-style"); len(q) != 1 || q[0].Arg != "" {
		t.Fatalf("quiet style query %#v", q)
	}
	m.Update(InMsg{wire.Result{Query: "output-style", Output: "output style: default\nstyles: default, concise"}})
	if strings.Contains(trText(m), "styles: default") || strings.Contains(footer(m), "style") {
		t.Fatalf("quiet answer printed or default shown:\n%s\n%q", trText(m), footer(m))
	}
	m.runSlash("/output-style")
	m.Update(InMsg{wire.Result{Query: "output-style", Output: "output style: explanatory\nstyles: default, explanatory"}})
	if !strings.Contains(trText(m), "styles: default, explanatory") || !strings.Contains(footer(m), "style explanatory") {
		t.Fatalf("listing:\n%s\n%q", trText(m), footer(m))
	}
	m.Update(InMsg{wire.Result{Query: "output-style", Output: "unknown style \"x\"", Error: true}})
	if !strings.Contains(footer(m), "style explanatory") {
		t.Fatal("an error changed the style")
	}
	typeInEnter(m, "/clear skip")
	if strings.Contains(footer(m), "style") {
		t.Fatalf("style kept after /clear: %q", footer(m))
	}
}

// The worktree tag stays in the footer's path part and the footer fits at
// any width, unicode names included.
func TestWorktreeTagNarrowAndUnicode(t *testing.T) {
	for _, w := range []int{24, 40, 60, 120} {
		m, _ := newM(t, Config{Dir: "/src/项目-wt-功能", Worktree: &WorktreeInfo{Name: "功能", Branch: "feat/功能-🚀"}}, w, 20)
		m.invSkills = 1
		f := m.statusLine()
		if ansi.StringWidth(f) > w {
			t.Fatalf("width %d: footer %d %q", w, ansi.StringWidth(f), ansi.Strip(f))
		}
		if w >= 120 && !strings.Contains(ansi.Strip(f), "⎇ 功能 (feat/功能-🚀)") {
			t.Fatalf("tag: %q", ansi.Strip(f))
		}
	}
}

// User commands: the hint shows their argument hint and scope; the list is
// asked for again after every turn; a malformed answer leaves the menu.
func TestUserCommandsRefreshAndHint(t *testing.T) {
	t.Cleanup(func() { userCmds.list, userCmds.problems, userCmds.show = nil, nil, false })
	m, r := newM(t, Config{}, 120, 30)
	m.Update(InMsg{wire.Result{Query: "commands", Output: cmdsJSON}})
	typeIn(m, "/rev")
	rows := ansi.Strip(strings.Join(m.suggestRows(), "\n"))
	if !strings.Contains(rows, "/review <pr>") || !strings.Contains(rows, "review a PR (user)") {
		t.Fatalf("rows:\n%s", rows)
	}
	m.comp.Reset()
	before := len(r.queries("commands"))
	m.Update(InMsg{wire.Done{}})
	if len(r.queries("commands")) != before+1 {
		t.Fatal("not refreshed after the turn")
	}
	m.Update(InMsg{wire.Result{Query: "commands", Output: "{garbage"}})
	if len(userCmds.list) != 2 {
		t.Fatalf("garbage dropped the menu: %d", len(userCmds.list))
	}
	// /commands with nothing defined says how to add one.
	m.Update(InMsg{wire.Result{Query: "commands", Output: `{"commands":[]}`}})
	userCmds.show = true
	m.Update(InMsg{wire.Result{Query: "commands", Output: `{"commands":[]}`}})
	if !strings.Contains(trText(m), "no prompt commands yet") {
		t.Fatalf("%s", trText(m))
	}
	// /commands against an old server shows its error.
	userCmds.show = true
	m.Update(InMsg{wire.Result{Query: "commands", Output: "unknown query", Error: true}})
	if !strings.Contains(trText(m), "commands: unknown query") {
		t.Fatal("error not shown on /commands")
	}
}

// A user command typed with a paste: the server gets the line with the paste
// expanded; the transcript keeps the token.
func TestUserCommandWithPaste(t *testing.T) {
	t.Cleanup(func() { userCmds.list, userCmds.problems, userCmds.show = nil, nil, false })
	m, r := newM(t, Config{Bypass: true}, 120, 30)
	m.Update(InMsg{wire.Result{Query: "commands", Output: cmdsJSON}})
	typeIn(m, "/review 42 ")
	body := "diff\n+a\n-b\n c"
	m.Update(pasteMsg(body))
	m.Update(kp("enter"))
	s := r.lastSubmit(t)
	if s.Text != "/review 42 "+body || !s.Bypass {
		t.Fatalf("submit %+v", s)
	}
	if !strings.Contains(trText(m), "/review 42 [Pasted text #1 +4 lines]") {
		t.Fatalf("%s", trText(m))
	}
}

func pasteMsg(s string) tea.PasteMsg { return tea.PasteMsg{Content: s} }
