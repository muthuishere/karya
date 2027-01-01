package ui

// Edge cases across the screen: narrow and wide terminals, unicode, pastes,
// slash commands, asks in both permission modes.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

// recorder captures every outbound frame.
type recorder struct{ out []wire.Out }

func (r *recorder) send(o wire.Out) { r.out = append(r.out, o) }

func (r *recorder) submits() []wire.Submit {
	var s []wire.Submit
	for _, o := range r.out {
		if v, ok := o.(wire.Submit); ok {
			s = append(s, v)
		}
	}
	return s
}

func (r *recorder) lastSubmit(t *testing.T) wire.Submit {
	t.Helper()
	s := r.submits()
	if len(s) == 0 {
		t.Fatalf("no submit sent; frames %#v", r.out)
	}
	return s[len(s)-1]
}

func (r *recorder) queries(name string) []wire.Query {
	var q []wire.Query
	for _, o := range r.out {
		if v, ok := o.(wire.Query); ok && v.Name == name {
			q = append(q, v)
		}
	}
	return q
}

func newM(t *testing.T, cfg Config, w, h int) (*Model, *recorder) {
	t.Helper()
	r := &recorder{}
	cfg.Send = r.send
	m := New(cfg)
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m, r
}

func typeIn(m *Model, s string) {
	for _, r := range s {
		m.Update(kp(string(r)))
	}
}

// ---- footer ------------------------------------------------------------------

// A folder path of wide runes (CJK, emoji) in a narrow window must be cut by
// display width, never by a rune index that can go negative.
func TestFooterWideRunePathNarrow(t *testing.T) {
	for _, dir := range []string{
		"/" + strings.Repeat("項目", 20),
		"/" + strings.Repeat("🚀", 30),
		"/data/" + strings.Repeat("ü", 60),
	} {
		for w := 1; w <= 120; w++ {
			m, _ := newM(t, Config{Dir: dir, Model: "a/b"}, w, 20)
			m.Update(InMsg{wire.Usage{Context: 12_345, Window: 200_000}})
			m.invSkills = 3
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("dir %q width %d: panic %v", dir, w, r)
					}
				}()
				f := m.statusLine()
				if got := ansi.StringWidth(f); got > max(w, 1) && w >= 24 {
					t.Fatalf("dir %q width %d: footer %d cells wide: %q", dir, w, got, ansi.Strip(f))
				}
			}()
		}
	}
}

// The footer keeps the end of a long path ("…/deep/dir"), the counts on the
// right, and fits the terminal exactly.
func TestFooterLongPathKeepsTail(t *testing.T) {
	dir := "/very/long/" + strings.Repeat("segment/", 20) + "the-project"
	m, _ := newM(t, Config{Dir: dir}, 80, 20)
	m.invSkills = 2
	f := footer(m)
	if !strings.Contains(f, "…") || !strings.Contains(f, "the-project") || !strings.Contains(f, "ctrl+p commands") {
		t.Fatalf("footer %q", f)
	}
	if ansi.StringWidth(m.statusLine()) != 80 {
		t.Fatalf("footer width %d, want 80", ansi.StringWidth(m.statusLine()))
	}
}

// Context above the window still renders (pct over 100) and a tiny count has
// no "k".
func TestFooterContextOverWindowAndSmall(t *testing.T) {
	m, _ := newM(t, Config{Model: "a/b"}, 160, 20)
	m.Update(InMsg{wire.Usage{Context: 300_000, Window: 200_000}})
	if f := footer(m); !strings.Contains(f, "300.0k (150%)") || !strings.Contains(f, "▰▰▰▰▰▰") {
		t.Fatalf("over window: %q", f)
	}
	m.Update(InMsg{wire.Usage{Context: 999}})
	if f := footer(m); !strings.Contains(f, "999") || strings.Contains(f, "%") {
		t.Fatalf("small: %q", f)
	}
}

// /model with the same model keeps the numbers; a switch drops them; the
// quiet startup model query too.
func TestFooterSetModelSameKeepsContext(t *testing.T) {
	m, _ := newM(t, Config{Model: "a/b"}, 160, 20)
	m.Update(InMsg{wire.Usage{Context: 50_000, Window: 100_000}})
	m.Update(InMsg{wire.Result{Query: "model", Output: "a/b"}})
	if f := footer(m); !strings.Contains(f, "(50%)") {
		t.Fatalf("same model dropped the context: %q", f)
	}
	m.quietModel = true
	m.Update(InMsg{wire.Result{Query: "model", Output: "c/d (default)"}})
	if m.usage.Model != "c/d" || strings.Contains(footer(m), "50.0k") {
		t.Fatalf("startup model: %q %q", m.usage.Model, footer(m))
	}
}

// "N turns in <time>" restarts at /clear and /resume; the time is short.
func TestFooterTurnsSpanResets(t *testing.T) {
	m, _ := newM(t, Config{Model: "a/b"}, 160, 20)
	typeIn(m, "one")
	m.Update(kp("enter"))
	m.Update(InMsg{wire.Done{}})
	typeIn(m, "two")
	m.Update(kp("enter"))
	if f := footer(m); !strings.Contains(f, "2 turns in ") {
		t.Fatalf("turns: %q", f)
	}
	m.Update(InMsg{wire.Done{}})
	typeIn(m, "/clear skip")
	m.Update(kp("enter"))
	if f := footer(m); strings.Contains(f, "turns") {
		t.Fatalf("after clear: %q", f)
	}
	typeIn(m, "three")
	m.Update(kp("enter"))
	if f := footer(m); !strings.Contains(f, "1 turns in ") {
		t.Fatalf("after clear and a turn: %q", f)
	}
}

// ---- whole screen invariants ------------------------------------------------

// Every state at every width: no panic, no line wider than the screen, never
// taller than the window.
func TestViewFitsAtAllWidths(t *testing.T) {
	hermetic(t)
	long := strings.Repeat("长文本🙂 with a very long line that never breaks ", 20)
	states := map[string]func(m *Model){
		"idle": func(m *Model) {},
		"busy": func(m *Model) {
			m.Update(InMsg{wire.Text{Delta: long}})
		},
		"ask": func(m *Model) {
			m.Update(InMsg{wire.Ask{ID: "1", Prompt: "Allow bash " + long + "?"}})
		},
		"askOptions": func(m *Model) {
			m.Update(InMsg{wire.Ask{ID: "1", Prompt: "pick", Options: []string{long, "B", "日本"}}})
		},
		"todos": func(m *Model) {
			m.Update(InMsg{wire.Todo{Items: []wire.TodoItem{{Text: long, Status: "active"}, {Text: "x", Status: "done"}}}})
		},
		"dropdown": func(m *Model) { typeIn(m, "/") },
		"nomatch":  func(m *Model) { typeIn(m, "/zzzzzzzzzzzzzzzzzzzzzzzzzzzzz") },
		"picker":   func(m *Model) { m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}) },
		"input": func(m *Model) {
			m.comp.SetValue(long)
		},
		"tallpaste": func(m *Model) { m.Update(tea.PasteMsg{Content: strings.Repeat("🙂\n", 3)}) },
		"tools": func(m *Model) {
			m.Update(InBatch{wire.ToolCall{ID: "1", Name: "bash", Summary: long}, wire.ToolResult{ID: "1", OK: true, Output: long}})
		},
		"agents": func(m *Model) {
			m.Update(InMsg{wire.ToolCall{ID: "t", Name: "task", Args: map[string]any{"description": long}}})
		},
	}
	for name, set := range states {
		for _, w := range []int{1, 2, 10, 20, 23, 24, 25, 40, 80, 200} {
			for _, h := range []int{1, 5, 24} {
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("%s %dx%d: panic %v", name, w, h, r)
						}
					}()
					m, _ := newM(t, Config{Model: "p/m", Folder: "f", Dir: "/tmp/項目"}, w, h)
					set(m)
					v := m.ViewString()
					lines := strings.Split(v, "\n")
					if len(lines) > max(h, 2) {
						t.Fatalf("%s %dx%d: %d lines", name, w, h, len(lines))
					}
					// The layout's floor is 20 columns plus the margins.
					limit := max(w, 24)
					for i, l := range lines {
						if lw := ansi.StringWidth(l); lw > limit {
							t.Fatalf("%s %dx%d: line %d is %d wide: %q", name, w, h, i, lw, ansi.Strip(l))
						}
					}
				}()
			}
		}
	}
}

// Resizing back and forth keeps the input and its text.
func TestResizeKeepsInput(t *testing.T) {
	m, _ := newM(t, Config{}, 80, 24)
	typeIn(m, "héllo 🙂 wörld")
	for _, w := range []int{10, 200, 1, 80} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 24})
	}
	if m.ComposerValue() != "héllo 🙂 wörld" {
		t.Fatalf("composer %q", m.ComposerValue())
	}
	if !strings.Contains(ansi.Strip(m.ViewString()), "héllo 🙂 wörld") {
		t.Fatal("input not on screen after resizes")
	}
}

// ---- pastes ------------------------------------------------------------------

// Many pastes get increasing numbers, each expands to its own content, and a
// token typed by hand that matches no paste is sent as typed.
func TestManyPastesExpandEach(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	var bodies []string
	for i := 1; i <= 12; i++ {
		b := strings.TrimSuffix(strings.Repeat(fmt.Sprintf("paste %d 🙂\n", i), 5), "\n")
		bodies = append(bodies, b)
		m.Update(tea.PasteMsg{Content: b})
		m.comp.InsertString(" ")
	}
	if v := m.ComposerValue(); !strings.Contains(v, "[Pasted text #12 +5 lines]") || !strings.Contains(v, "[Pasted text #1 +5 lines]") {
		t.Fatalf("composer %q", v)
	}
	m.comp.InsertString("[Pasted text #99 +3 lines] [Image #7] [Pasted text #1 +6 lines]")
	m.Update(kp("enter"))
	s := r.lastSubmit(t).Text
	for i, b := range bodies {
		if !strings.Contains(s, b) {
			t.Fatalf("paste %d missing from %q", i+1, s)
		}
	}
	for _, lit := range []string{"[Pasted text #99 +3 lines]", "[Image #7]", "[Pasted text #1 +6 lines]"} {
		if !strings.Contains(s, lit) {
			t.Fatalf("hand-typed %s was changed: %q", lit, s)
		}
	}
	// The transcript shows the tokens, not the bulk.
	if strings.Contains(trText(m), "paste 3 🙂\npaste 3") {
		t.Fatal("transcript shows the pasted bulk")
	}
}

// A short paste stays inline; exactly the thresholds collapse.
func TestPasteThresholds(t *testing.T) {
	var p pastes
	if got := p.text("a\nb\nc"); got != "a\nb\nc" {
		t.Fatalf("3 lines: %q", got)
	}
	if got := p.text("a\nb\nc\nd"); got != "[Pasted text #1 +4 lines]" {
		t.Fatalf("4 lines: %q", got)
	}
	if got := p.text(strings.Repeat("x", collapseChars-1)); strings.HasPrefix(got, "[") {
		t.Fatalf("under chars collapsed")
	}
	if got := p.text(strings.Repeat("x", collapseChars)); got != "[Pasted text #2 +1 lines]" {
		t.Fatalf("chars: %q", got)
	}
	if got := p.expand("[Pasted text #2 +1 lines]"); got != strings.Repeat("x", collapseChars) {
		t.Fatal("expand chars")
	}
	var empty pastes
	if got := empty.expand("[Image #1]"); got != "[Image #1]" {
		t.Fatalf("no pastes: %q", got)
	}
}

// A dragged path with escaped spaces, quotes, or not an image, or not a file.
func TestDroppedImageVariants(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "Screen Shot 2026 at 10.00.PNG")
	os.WriteFile(img, []byte("x"), 0o600)
	txt := filepath.Join(dir, "notes.txt")
	os.WriteFile(txt, []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(dir, "d.png"), 0o700)
	cases := []struct {
		in   string
		want bool
	}{
		{strings.ReplaceAll(img, " ", `\ `), true},
		{`"` + img + `"`, true},
		{"'" + img + "'", true},
		{"  " + img + "\n", true},
		{txt, false},
		{filepath.Join(dir, "missing.png"), false},
		{filepath.Join(dir, "d.png"), false},
		{img + "\n" + img, false},
	}
	for _, c := range cases {
		p, ok := droppedImage(c.in)
		if ok != c.want || (ok && p != img) {
			t.Errorf("droppedImage(%q) = %q %v", c.in, p, ok)
		}
	}
}

// An image path with spaces is quoted when sent; a dropped image in an ask
// answer is sent as typed (no token).
func TestDroppedImageInAskIsTyped(t *testing.T) {
	img := filepath.Join(t.TempDir(), "a b.png")
	os.WriteFile(img, []byte("x"), 0o600)
	m, r := newM(t, Config{}, 100, 30)
	m.Update(InMsg{wire.Ask{ID: "q", Prompt: "which file?", Options: []string{"Other"}}})
	m.Update(tea.PasteMsg{Content: img})
	if m.ComposerValue() != img {
		t.Fatalf("composer in ask = %q", m.ComposerValue())
	}
	m.Update(kp("enter"))
	var ans *wire.Answer
	for _, o := range r.out {
		if a, ok := o.(wire.Answer); ok {
			ans = &a
		}
	}
	if ans == nil || ans.Text != img || ans.AskID != "q" {
		t.Fatalf("answer %+v", ans)
	}
}

// History recall of a prompt with a token resends the same paste.
func TestHistoryRecallKeepsPaste(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	body := "a\nb\nc\nd\ne"
	m.Update(tea.PasteMsg{Content: body})
	m.Update(kp("enter"))
	m.Update(InMsg{wire.Done{}})
	m.Update(kp("up"))
	if m.ComposerValue() != "[Pasted text #1 +5 lines]" {
		t.Fatalf("recalled %q", m.ComposerValue())
	}
	m.Update(kp("enter"))
	if s := r.submits(); len(s) != 2 || s[1].Text != body {
		t.Fatalf("submits %#v", s)
	}
}

// A paste given to a builtin command that sends text (/huddle) or a query
// (/handover note) reaches the server expanded, like a prompt.
func TestPasteTokenInSlashCommandArgExpands(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	body := "l1\nl2\nl3\nl4"
	typeIn(m, "/huddle ")
	m.Update(tea.PasteMsg{Content: body})
	m.Update(kp("enter"))
	if s := r.lastSubmit(t).Text; !strings.Contains(s, body) || strings.Contains(s, "[Pasted text") {
		t.Fatalf("huddle sent %q", s)
	}
	m.Update(InMsg{wire.Done{}})
	typeIn(m, "/handover ")
	m.Update(tea.PasteMsg{Content: body})
	m.Update(kp("enter"))
	q := r.queries("handover")
	if len(q) != 1 || q[0].Arg != body {
		t.Fatalf("handover query %#v", q)
	}
	if !strings.Contains(trText(m), "/handover [Pasted text #2 +4 lines]") {
		t.Fatalf("transcript should show the token:\n%s", trText(m))
	}
}

// /huddle runs in the session's permission mode, like any prompt.
func TestHuddleCarriesBypass(t *testing.T) {
	m, r := newM(t, Config{Bypass: true}, 100, 30)
	typeIn(m, "/huddle pick a db")
	m.Update(kp("enter"))
	s := r.lastSubmit(t)
	if !s.Bypass || !strings.Contains(s.Text, "pick a db") {
		t.Fatalf("huddle submit %+v", s)
	}
	if !m.busy || m.turn != 1 {
		t.Fatalf("busy %v turn %d", m.busy, m.turn)
	}
}

// ---- slash commands ---------------------------------------------------------

// "//x" sends "/x" text to the model as typed and history keeps it as typed,
// so recalling it does not turn it into a command.
func TestDoubleSlashEscapeAndHistory(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	typeIn(m, "//help me")
	m.Update(kp("enter"))
	if s := r.lastSubmit(t).Text; s != "//help me" {
		t.Fatalf("sent %q", s)
	}
	if !strings.Contains(trText(m), "/help me") {
		t.Fatal("transcript")
	}
	m.Update(InMsg{wire.Done{}})
	m.Update(kp("up"))
	m.Update(kp("enter"))
	if s := r.submits(); len(s) != 2 || s[1].Text != "//help me" {
		t.Fatalf("recalled //x ran as a command; submits %#v\n%s", s, trText(m))
	}
}

// Unique prefixes run; ambiguous and unknown ones say so; aliases work.
func TestSlashPrefixesAndUnknown(t *testing.T) {
	t.Cleanup(func() { userCmds.list = nil })
	m, r := newM(t, Config{}, 100, 30)
	if ok, _ := m.runSlash("/sess"); !ok || len(r.queries("sessions")) != 1 {
		t.Fatalf("unique prefix /sess: %#v", r.out)
	}
	if ok, _ := m.runSlash("/m"); !ok || !strings.Contains(trText(m), "unknown command /m") {
		t.Fatal("ambiguous /m should say unknown")
	}
	if ok, _ := m.runSlash("/nope"); !ok || !strings.Contains(trText(m), "unknown command /nope  (/help lists them)") {
		t.Fatal("unknown")
	}
	if ok, _ := m.runSlash("/"); !ok || !strings.Contains(trText(m), "unknown command /  (") {
		t.Fatalf("bare slash:\n%s", trText(m))
	}
	m.setUserCommands(wire.Result{Query: "commands", Output: `{"commands":[{"name":"zeta:run","scope":"user","description":"z","user_invocable":true}]}`})
	if ok, _ := m.runSlash("/zet"); !ok || !strings.Contains(trText(m), "did you mean /zeta:run?") {
		t.Fatal("user command prefix must not run it")
	}
	if ok, _ := m.runSlash("/zeta:run now"); ok {
		t.Fatal("a user command is submitted, not handled")
	}
	if ok, _ := m.runSlash("not a command"); ok {
		t.Fatal("plain text")
	}
}

// Tab completes the highlighted row; arrows wrap; a typed unique word plus
// tab adds a trailing space.
func TestTabCompletionAndArrows(t *testing.T) {
	m, _ := newM(t, Config{}, 100, 30)
	typeIn(m, "/ses")
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.ComposerValue() != "/sessions " {
		t.Fatalf("tab: %q", m.ComposerValue())
	}
	m.comp.Reset()
	typeIn(m, "/re")
	n := len(matches("re"))
	if n < 3 {
		t.Fatalf("want several /re commands, got %d", n)
	}
	m.Update(kp("up")) // wraps to the last
	if m.sugAt != n-1 {
		t.Fatalf("sugAt %d want %d", m.sugAt, n-1)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.sugAt != 0 {
		t.Fatalf("down wrap: %d", m.sugAt)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if want := "/" + matches("re")[1].name + " "; m.ComposerValue() != want {
		t.Fatalf("tab on row 2: %q want %q", m.ComposerValue(), want)
	}
	// No match: tab is typed into the input, nothing completes.
	m.comp.Reset()
	typeIn(m, "/zzz")
	if m.complete() {
		t.Fatal("completed a non-command")
	}
	if !strings.Contains(ansi.Strip(m.ViewString()), "no command /zzz") {
		t.Fatal("hint line missing")
	}
}

// The dropdown's hint line counts rows when more than maxSuggest match, and
// the highlighted row stays visible when the cursor moves past the window.
func TestDropdownScrollsAndCounts(t *testing.T) {
	m, _ := newM(t, Config{}, 120, 40)
	typeIn(m, "/")
	all := len(matches(""))
	for i := 0; i < maxSuggest+2; i++ {
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	rows := m.suggestRows()
	if len(rows) != maxSuggest+1 {
		t.Fatalf("rows %d", len(rows))
	}
	hint := ansi.Strip(rows[len(rows)-1])
	if !strings.Contains(hint, fmt.Sprintf("%d of %d", maxSuggest+3, all)) {
		t.Fatalf("hint %q", hint)
	}
	sel := matches("")[maxSuggest+2].name
	found := false
	for _, r := range rows {
		if strings.Contains(ansi.Strip(r), "/"+sel) {
			found = true
		}
	}
	if !found {
		t.Fatalf("highlighted /%s not visible", sel)
	}
}

// /help lists every builtin and the user's commands.
func TestHelpListsAll(t *testing.T) {
	h := helpText()
	for _, c := range []string{"/rename", "/output-style", "/keybindings", "/commands", "/clear", "/resume", "/name"} {
		if !strings.Contains(h, c) {
			t.Errorf("help lacks %s", c)
		}
	}
}

// ---- asks / permission prompts ---------------------------------------------

// Both modes: y/n keys, arrows + enter, and a typed answer; the mode never
// changes the ask flow (the server decides when to ask).
func TestAskInBothModes(t *testing.T) {
	for _, bypass := range []bool{false, true} {
		m, r := newM(t, Config{Bypass: bypass}, 100, 30)
		answers := func() []wire.Answer {
			var a []wire.Answer
			for _, o := range r.out {
				if v, ok := o.(wire.Answer); ok {
					a = append(a, v)
				}
			}
			return a
		}
		m.Update(InMsg{wire.Ask{ID: "1", Prompt: "Allow bash rm -rf build?"}})
		if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "Allow") || !strings.Contains(v, "Deny") {
			t.Fatalf("bypass=%v ask box:\n%s", bypass, v)
		}
		m.Update(kp("n"))
		m.Update(InMsg{wire.Ask{ID: "2", Prompt: "Allow bash ls?"}})
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown}) // wraps back to Allow
		m.Update(kp("enter"))
		m.Update(InMsg{wire.Ask{ID: "3", Prompt: "Which branch?", Options: []string{"main", "dev"}}})
		typeIn(m, "feature/ü")
		m.Update(kp("enter"))
		a := answers()
		if len(a) != 3 || a[0].Text != "no" || a[1].Text != "yes" || a[2].Text != "feature/ü" || a[2].AskID != "3" {
			t.Fatalf("bypass=%v answers %#v", bypass, a)
		}
		if m.ask != nil || m.bypass != bypass {
			t.Fatalf("bypass=%v: ask %v mode %v", bypass, m.ask, m.bypass)
		}
		// The info line names only the two modes.
		info := ansi.Strip(m.infoLine())
		if bypass != strings.Contains(info, "Bypass") || bypass == strings.Contains(info, "Default") {
			t.Fatalf("info %q", info)
		}
	}
}

// shift+tab cycles default -> plan -> bypass -> default, and each prompt carries it.
func TestShiftTabThreeModes(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	want := []string{"default", "plan", "bypass", "default"}
	for i := 0; i < len(want); i++ {
		typeIn(m, "p")
		m.Update(kp("enter"))
		m.Update(InMsg{wire.Done{}})
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	}
	s := r.submits()
	for i, v := range s {
		if v.Mode != want[i] || v.Bypass != (want[i] == "bypass") {
			t.Fatalf("submit %d mode=%q bypass=%v, want mode=%q", i, v.Mode, v.Bypass, want[i])
		}
	}
}

// An ask whose options are all empty must not crash on enter or arrows.
func TestAskEmptyOptionsNoPanic(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	m.Update(InMsg{wire.Ask{ID: "e", Prompt: "?", Options: []string{""}}})
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("panic: %v", p)
		}
	}()
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(kp("up"))
	m.ViewString()
	m.Update(kp("enter"))
	_ = r
}

// The option key is the first letter: options sharing a letter answer the
// first; a unicode option has a usable key.
func TestAskOptionKeys(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	m.Update(InMsg{wire.Ask{ID: "u", Prompt: "?", Options: []string{"Über", "Ja"}}})
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("panic: %v", p)
		}
	}()
	m.Update(kp("j"))
	var got string
	for _, o := range r.out {
		if a, ok := o.(wire.Answer); ok {
			got = a.Text
		}
	}
	if got != "Ja" {
		t.Fatalf("answer %q", got)
	}
}

// A unicode option is answered by its first letter.
func TestAskUnicodeOptionKey(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	m.Update(InMsg{wire.Ask{ID: "u", Prompt: "?", Options: []string{"Über", "Ja"}}})
	m.Update(kp("ü"))
	var got string
	for _, o := range r.out {
		if a, ok := o.(wire.Answer); ok {
			got = a.Text
		}
	}
	if got != "Über" {
		t.Fatalf("answer %q", got)
	}
}

// A paste made before a question arrives is answered with what it stands for.
func TestPasteThenAskAnswerExpands(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	body := "a\nb\nc\nd"
	m.Update(tea.PasteMsg{Content: body})
	m.Update(InMsg{wire.Ask{ID: "q", Prompt: "details?"}})
	m.Update(kp("enter"))
	var ans *wire.Answer
	for _, o := range r.out {
		if a, ok := o.(wire.Answer); ok {
			ans = &a
		}
	}
	if ans == nil || ans.Text != body {
		t.Fatalf("answer %+v", ans)
	}
}

// esc during a question, then the turn ends: the question is gone, the next
// enter is a new prompt (not an answer to a dead ask), state is idle.
func TestCancelDuringAskClearsIt(t *testing.T) {
	var states []string
	r := &recorder{}
	m := New(Config{Send: r.send, OnState: func(st, _, _ string) { states = append(states, st) }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	typeInEnter(m, "go")
	m.Update(InMsg{wire.Ask{ID: "q", Prompt: "Allow bash ls?"}})
	m.Update(kp("esc"))
	m.Update(InMsg{wire.Done{Reason: "cancelled"}})
	if m.ask != nil || states[len(states)-1] != "idle" {
		t.Fatalf("ask %v state %v", m.ask, states[len(states)-1])
	}
	typeInEnter(m, "next")
	for _, o := range r.out {
		if _, ok := o.(wire.Answer); ok {
			t.Fatalf("answered a dead ask: %#v", r.out)
		}
	}
	if s := r.lastSubmit(t); s.Text != "next" {
		t.Fatalf("submit %+v", s)
	}
}

// A question that expired on the server closes here; another one stays (#15).
func TestExpiredQuestionCloses(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(InMsg{wire.Ask{ID: "q", Prompt: "Allow bash? ls"}})
	m.Update(InMsg{wire.Notice{Text: "other", AskID: "x"}})
	if m.ask == nil {
		t.Fatal("another question's notice closed this one")
	}
	m.Update(InMsg{wire.Notice{Text: "not answered in time", AskID: "q"}})
	if m.ask != nil {
		t.Fatal("the expired question is still open")
	}
}

// On Windows the console reports the Shift key of each capital in a paste as a
// NUL of its own. None of them may stay: not in a path, which would then name
// no file, nor in a long paste, which shows as a token and is sent as it is.
func TestPasteDropsWindowsNULs(t *testing.T) {
	img := filepath.Join(t.TempDir(), "Shot.png")
	os.WriteFile(img, []byte("x"), 0o600)
	m, _ := newM(t, Config{}, 100, 30)
	m.Update(tea.PasteMsg{Content: "\x00" + strings.ReplaceAll(img, "S", "\x00S")})
	if got := m.ComposerValue(); got != "[Image #1] " {
		t.Fatalf("composer %q", got)
	}
	m, _ = newM(t, Config{}, 100, 30)
	m.Update(tea.PasteMsg{Content: strings.Repeat("\x00Line\r", 40)})
	if got := m.pastes.expand(m.ComposerValue()); strings.Contains(got, "\x00") || !strings.Contains(got, "Line\nLine") {
		t.Fatalf("sent %q", got)
	}
}
