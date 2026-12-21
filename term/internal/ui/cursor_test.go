//go:build !windows

package ui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"

	"github.com/muthuishere/karya/term/internal/wire"
)

// termUI is the UI running in a real Bubble Tea program whose output goes to
// a terminal emulator: what the tests look at is the emulator's screen and
// the emulator's own cursor, not the View struct.
type termUI struct {
	t   *testing.T
	m   *Model
	p   *tea.Program
	mu  sync.Mutex
	emu *vt.Emulator
	raw bytes.Buffer // everything the program wrote

	answer func(string) // sends the terminal's replies; nil: it answers nothing
}

// The emulator takes byte 0x9c inside a UTF-8 window title for the title's
// end and prints the rest of it; terminals do not.
var titleRe = regexp.MustCompile("\x1b\\][012];[^\x07]*\x07")

// noInit skips the UI's Init: its wait for a remote image would outlive the
// program and take another test's.
type noInit struct{ *Model }

func (noInit) Init() tea.Cmd { return nil }

func (u *termUI) Write(b []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.raw.Write(b)
	for _, mode := range []string{"2026", "2027"} { // known here, and off
		if u.answer != nil && bytes.Contains(b, []byte("\x1b[?"+mode+"$p")) {
			go u.answer("\x1b[?" + mode + ";2$y")
		}
	}
	// Without a tty Bubble Tea counts on the driver to turn LF into CR LF.
	u.emu.Write(bytes.ReplaceAll(titleRe.ReplaceAll(b, nil), []byte("\n"), []byte("\r\n")))
	return len(b), nil
}

// startTermUI runs a UI of w x h. With answers, the terminal says it knows
// synchronized updates and grapheme widths, which changes how Bubble Tea
// moves the cursor and counts cells; without, it answers nothing.
func startTermUI(t *testing.T, w, h int, answers bool) *termUI {
	t.Helper()
	u := &termUI{t: t, m: New(Config{}), emu: vt.NewEmulator(w, h)}
	in, keys := io.Pipe()
	go io.Copy(io.Discard, u.emu) // it blocks on replies nobody reads
	if answers {
		u.answer = func(s string) { io.WriteString(keys, s) }
	}
	u.p = tea.NewProgram(noInit{u.m}, tea.WithInput(in), tea.WithOutput(u), tea.WithWindowSize(w, h), tea.WithColorProfile(colorprofile.TrueColor), tea.WithoutSignals())
	done := make(chan struct{})
	go func() { u.p.Run(); close(done) }()
	t.Cleanup(func() {
		u.p.Kill()
		<-done
		keys.Close()
		u.emu.Close()
	})
	return u
}

// do runs fn on the UI's goroutine.
func (u *termUI) do(fn func(m *Model)) {
	u.p.Send(CtlMsg{Fn: func(m *Model) tea.Cmd { fn(m); return nil }})
}

func (u *termUI) resize(w, h int) {
	u.mu.Lock()
	u.emu.Resize(w, h)
	u.mu.Unlock()
	u.p.Send(tea.WindowSizeMsg{Width: w, Height: h})
}

func (u *termUI) typed(s string) {
	for _, r := range s {
		u.p.Send(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func (u *termUI) keys(names ...string) {
	for _, n := range names {
		k, err := ParseKey(n)
		if err != nil {
			u.t.Fatal(err)
		}
		u.p.Send(k)
	}
}

// cursorOn says whether the terminal shows its cursor, and the row's text
// before the cursor and from it on. drawn counts cells in reverse video,
// which is how a program draws a cursor of its own.
func (u *termUI) cursorOn() (shown bool, before, from string, drawn int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	pos := u.emu.CursorPosition()
	var a, b strings.Builder
	for x := 0; x < u.emu.Width(); x++ {
		c := u.emu.CellAt(x, pos.Y)
		if c == nil {
			continue
		}
		if x < pos.X {
			a.WriteString(c.Content)
		} else {
			b.WriteString(c.Content)
		}
	}
	for y := 0; y < u.emu.Height(); y++ {
		for x := 0; x < u.emu.Width(); x++ {
			if c := u.emu.CellAt(x, y); c != nil && c.Style.Attrs&uv.AttrReverse != 0 {
				drawn++
			}
		}
	}
	return !u.emu.CursorHidden(), a.String(), strings.TrimRight(b.String(), " "), drawn
}

func (u *termUI) wait(what string, ok func() bool) {
	u.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			shown, before, from, drawn := u.cursorOn()
			u.mu.Lock()
			defer u.mu.Unlock()
			u.t.Fatalf("%s: cursor shown=%v at %v, before %q, from %q, %d drawn\n%s", what, shown, u.emu.CursorPosition(), before, from, drawn, u.emu.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// at waits for the one cursor to sit between the texts before and from.
func (u *termUI) at(what, before, from string) {
	u.t.Helper()
	u.wait(what, func() bool {
		shown, b, f, drawn := u.cursorOn()
		return shown && drawn == 0 && strings.HasSuffix(b, before) && f == from
	})
}

// hidden waits until want is on screen and no cursor is.
func (u *termUI) hidden(what, want string) {
	u.t.Helper()
	u.wait(what, func() bool {
		shown, _, _, drawn := u.cursorOn()
		u.mu.Lock()
		defer u.mu.Unlock()
		return !shown && drawn == 0 && strings.Contains(u.emu.String(), want)
	})
}

const placeholder = "Ask anything, or / for commands"

func TestOneCursorInComposer(t *testing.T) {
	for _, answers := range []bool{false, true} {
		t.Run(fmt.Sprintf("answers=%v", answers), func(t *testing.T) {
			u := startTermUI(t, 60, 30, answers)
			u.at("empty prompt", "┃  › ", placeholder)
			u.typed("hello")
			u.at("typed", "› hello", "")
			u.keys("left", "left")
			u.at("moved left", "› hel", "lo")
			u.keys("home")
			u.at("home", "› ", "hello")

			u.do(func(m *Model) { m.setInput([]rune("日本語 😀 x"), 5) })
			u.at("wide characters", "› 日本語 😀", " x")
			u.do(func(m *Model) { m.setInput([]rune("日本語 😀 x"), 2) })
			u.at("between wide characters", "› 日本", "語 😀 x")

			u.do(func(m *Model) { m.setInput([]rune("one\ntwo\nthree"), 6) })
			u.at("second line", "› tw", "o")
			u.keys("up")
			u.at("first line", "› on", "e")
			u.do(func(m *Model) { m.setInput([]rune("one\n"), 4) })
			u.at("empty last line", "› ", "")

			long := strings.Repeat("abcdefghi ", 12)
			u.do(func(m *Model) { m.setInput([]rune(long+"end"), len(long)+3) })
			u.at("wrapped, at the end", "end", "")
			u.keys("up")
			u.wait("wrapped, a row up", func() bool {
				shown, b, f, _ := u.cursorOn()
				return shown && strings.HasSuffix(b, "› abcdefghi abcdefghi abc") && strings.HasPrefix(f, "defghi abc")
			})
			u.do(func(m *Model) { m.setInput([]rune("a"), 1) })
			u.at("short again", "› a", "")
			u.do(func(m *Model) { m.comp.Reset() })
			u.at("empty again", "› ", placeholder)
		})
	}
}

// A row filled to its last cell puts the cursor just past it, still on the
// panel, or at the start of the next row.
func TestOneCursorAtRowEdge(t *testing.T) {
	u := startTermUI(t, 40, 30, false)
	for n := 25; n <= 45; n++ {
		s := strings.Repeat("a", n-1) + "Z"
		u.do(func(m *Model) { m.setInput([]rune(s), n) })
		u.wait(fmt.Sprintf("%d letters", n), func() bool {
			shown, b, f, drawn := u.cursorOn()
			if !shown || drawn != 0 || f != "" {
				return false
			}
			if strings.HasSuffix(b, "› ") { // wrapped right after Z
				u.mu.Lock()
				defer u.mu.Unlock()
				return strings.Contains(u.emu.String(), "aZ")
			}
			return strings.HasSuffix(b, "Z")
		})
	}
}

// Emoji made of several code points: whichever width the terminal agreed on,
// the cursor follows the text as it is drawn.
func TestOneCursorAfterJoinedEmoji(t *testing.T) {
	u := startTermUI(t, 60, 30, true)
	for _, e := range []string{"👍🏽", "🇮🇳", "❤️", "👨‍👩‍👧", "é", "नि"} {
		in := []rune("x" + e + "yz")
		u.do(func(m *Model) { m.setInput(in, len(in)-1) })
		u.at(e, "› x"+e+"y", "z")
	}
}

func TestOneCursorScrolledAndResized(t *testing.T) {
	u := startTermUI(t, 60, 30, false)
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf("line%02d", i))
	}
	all := strings.Join(lines, "\n")
	u.do(func(m *Model) { m.comp.SetValue(all) }) // more rows than the input shows, no key since
	u.at("set and scrolled", "› line20", "")
	u.resize(60, 12) // the input shrinks to 4 rows, its cursor on the last
	u.at("smaller window, at the end", "› line20", "")
	u.resize(60, 30)
	u.at("bigger window, at the end", "› line20", "")
	u.keys("up", "up", "up", "up", "up", "up", "up", "up", "up", "up")
	u.at("scrolled up", "› line10", "")

	u.resize(50, 12)
	u.at("smaller window", "› line10", "")
	u.resize(90, 40)
	u.at("bigger window", "› line10", "")
	u.typed("!")
	u.at("typed after a resize", "› line10!", "")

	u.do(func(m *Model) { m.comp.Reset() })
	u.p.Send(tea.PasteMsg{Content: "p1\np2\np3"})
	u.at("short paste", "› p3", "")
	u.p.Send(tea.PasteMsg{Content: all})
	u.at("paste token", "[Pasted text #1 +20 lines]", "")
}

func TestOneCursorImageToken(t *testing.T) {
	img := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(img, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := startTermUI(t, 60, 30, false)
	u.typed("see")
	u.p.Send(tea.PasteMsg{Content: img})
	u.at("image token", "› see [Image #1] ", "")
	u.keys("left", "left")
	u.at("inside the token", "› see [Image #1", "]")
}

// Rows above and below the input move it; the cursor moves along.
func TestOneCursorWithRowsAround(t *testing.T) {
	u := startTermUI(t, 80, 30, false)
	u.typed("/the")
	u.at("slash menu", "› /the", "")
	u.keys("tab")
	u.at("completed", "› /theme ", "")
	u.do(func(m *Model) { m.comp.Reset() })
	u.p.Send(InMsg{In: wire.Queued{Position: 0, Prompt: "go"}}) // busy line
	u.p.Send(InMsg{In: wire.ToolCall{ID: "t1", Name: "task", Args: map[string]any{"description": "look around", "subagent_type": "explore"}}})
	u.at("busy", "› ", placeholder)
	u.typed("next")
	u.at("typing while it works", "› next", "")
	u.do(func(m *Model) {
		m.focusThread = &uiThread{ID: "th1", Name: "helper"}
		m.focusThreadTr = newTranscript(m.w)
	})
	u.typed("!")
	u.at("in a thread's view", "› next!", "")
}

func TestOneCursorInPicker(t *testing.T) {
	u := startTermUI(t, 80, 40, false)
	u.typed("draft")
	u.at("draft", "› draft", "")
	u.keys("ctrl+p")
	u.wait("picker", func() bool {
		shown, b, f, drawn := u.cursorOn()
		return shown && drawn == 0 && strings.HasSuffix(b, "│ › ") && strings.HasPrefix(f, "type to search")
	})
	u.typed("mod 日")
	u.wait("picker filter", func() bool {
		shown, b, f, drawn := u.cursorOn()
		return shown && drawn == 0 && strings.HasSuffix(b, "│ › mod 日") && strings.TrimSpace(f) == "│"
	})
	u.typed(strings.Repeat("w", 90) + "END") // longer than the box
	u.wait("long filter", func() bool {
		shown, b, f, drawn := u.cursorOn()
		return shown && drawn == 0 && strings.HasPrefix(strings.TrimSpace(b), "│ › …") && strings.HasSuffix(b, "wEND") && strings.TrimSpace(f) == "│"
	})
	u.keys("esc")
	u.at("back in the input", "› draft", "")

	u.do(func(m *Model) { // tabs and a header above the search line
		m.pick = &picker{title: "T", tabs: []string{"a", "b"}, sets: [][]pickItem{{{label: "x"}}, {}}, items: []pickItem{{label: "x"}},
			header: func(int) []string { return []string{"h1", "h2"} }}
	})
	u.typed("q")
	u.wait("tabbed picker", func() bool {
		shown, b, _, drawn := u.cursorOn()
		return shown && drawn == 0 && strings.HasSuffix(b, "│ › q")
	})
}

func TestNoCursorWhereNothingIsTyped(t *testing.T) {
	u := startTermUI(t, 80, 30, false)
	u.at("start", "› ", placeholder)
	u.p.Send(InMsg{In: wire.Ask{ID: "a1", Prompt: "run bash?", Options: []string{"Allow", "Always", "Deny"}}})
	u.hidden("permission prompt", "run bash?")
	u.typed("no, use rg") // an answer in words goes to the input
	u.at("typed answer", "› no, use rg", "")
	u.keys("enter")
	u.at("answered", "› ", placeholder)

	u.do(func(m *Model) { m.openSub(&subAgent{id: "s1", kind: "explore", desc: "look around"}) })
	u.hidden("sub-agent view", "esc back")
	u.keys("esc")
	u.at("back", "› ", placeholder)
}

// A multiplexer or a program that shows the terminal's cursor again does not
// make a second one: it is the one in use.
func TestOneCursorWhenShownAgain(t *testing.T) {
	u := startTermUI(t, 60, 30, false)
	u.typed("hi")
	u.at("typed", "› hi", "")
	u.emuWrite("\x1b[?25h")
	u.at("shown again", "› hi", "")
	u.typed(" there")
	u.at("typed on", "› hi there", "")

	u.do(func(m *Model) { m.openSub(&subAgent{id: "s1", kind: "explore", desc: "look around"}) })
	u.hidden("sub-agent view", "esc back")
	u.emuWrite("\x1b[?25h")
	if _, _, _, drawn := u.cursorOn(); drawn != 0 {
		t.Fatalf("%d drawn cursors beside the terminal's", drawn)
	}
	u.keys("esc")
	u.at("back", "› hi there", "")
}

func (u *termUI) emuWrite(s string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.emu.WriteString(s)
}

// The cursor keeps the terminal's own shape and colour: Karya never sets
// them, so there is nothing to put back when it exits.
func TestCursorShapeIsTheTerminals(t *testing.T) {
	u := startTermUI(t, 60, 30, false)
	u.typed("hi")
	u.at("typed", "› hi", "")
	u.keys("ctrl+p", "esc")
	u.at("back", "› hi", "")
	u.p.Quit()
	u.p.Wait()
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, seq := range []string{" q", "\x1b]12;", "\x1b]112"} {
		if strings.Contains(u.raw.String(), seq) {
			t.Errorf("the program wrote %q", seq)
		}
	}
	if u.emu.CursorHidden() {
		t.Error("the cursor stayed hidden after exit")
	}
}

// Writing to an agent at work: in a thread's view, with /tell, and with m
// from a sub-agent's view, typing goes to the input and so does the cursor.
func TestOneCursorWritingToAnAgent(t *testing.T) {
	u := startTermUI(t, 90, 30, false)
	u.p.Send(InMsg{In: wire.ThreadEvent{Kind: wire.KindThreadCreated, ThreadID: "thr-1", Status: "running", Text: "builder"}})
	u.do(func(m *Model) {
		m.openThread(uiThread{ID: "thr-1", Name: "builder", Status: "input_needed", Question: "MAIN or DEV?"})
	})
	u.typed("DEV")
	u.at("in the thread's view", "› DEV", "")
	u.keys("enter")
	u.at("sent", "› ", placeholder)
	u.p.Send(InMsg{In: wire.Result{Query: "thread_op", Error: true, Output: "thread thr-1: mailbox full"}})
	u.wait("a line more in the view", func() bool {
		u.mu.Lock()
		defer u.mu.Unlock()
		return strings.Contains(u.emu.String(), "mailbox full")
	})
	u.at("after the note", "› ", placeholder)
	u.keys("esc")
	u.typed("/tell thr-1 go on")
	u.at("/tell", "› /tell thr-1 go on", "")
	u.do(func(m *Model) { m.comp.Reset() })

	u.p.Send(InMsg{In: wire.ToolCall{ID: "call-7", Name: "task", Args: map[string]any{"prompt": "look around"}}})
	u.do(func(m *Model) { m.openSub(m.tr.subs()[0]) })
	u.hidden("sub-agent view", "esc back")
	u.keys("m")
	u.at("m", "› /tell call-7 ", "")
	u.typed("hurry")
	u.at("message typed", "› /tell call-7 hurry", "")
}

// Text set or pasted without a key press, in the very next frame: the input
// scrolls to its cursor, which is never outside the input.
func TestCursorInTheFrameAfterALongText(t *testing.T) {
	long := strings.Repeat("word ", 155) + "END"
	for name, put := range map[string]func(m *Model){
		"set":    func(m *Model) { m.comp.SetValue(strings.Repeat("line\n", 20) + "END") },
		"pasted": func(m *Model) { m.Update(tea.PasteMsg{Content: long}) },
		"resized": func(m *Model) {
			m.comp.SetValue(long)
			m.Update(tea.WindowSizeMsg{Width: 30, Height: 12})
		},
	} {
		m := New(Config{})
		m.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
		m.View()
		put(m)
		v := m.View()
		rows := strings.Split(ansi.Strip(v.Content), "\n")
		if c := v.Cursor; c == nil || !strings.HasSuffix(ansi.Cut(rows[c.Y], 0, c.X), "END") {
			t.Errorf("%s: cursor %+v\n%s", name, c, strings.Join(rows, "\n"))
		}
	}
}
