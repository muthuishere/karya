//go:build !windows

package e2e

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"
)

// termScreen is the terminal a tuiRun is shown on: an emulator fed with what
// karya writes to its pseudo-terminal. It answers no questions.
type termScreen struct {
	mu  sync.Mutex
	emu *vt.Emulator
}

func newTermScreen(t *testing.T, w, h int) *termScreen {
	s := &termScreen{emu: vt.NewEmulator(w, h)}
	go io.Copy(io.Discard, s.emu) // it blocks on replies nobody reads
	t.Cleanup(func() { s.emu.Close() })
	return s
}

// The emulator takes byte 0x9c inside a UTF-8 window title for the title's
// end and prints the rest of it; terminals do not.
var titleRe = regexp.MustCompile("\x1b\\][012];[^\x07]*\x07")

func (s *termScreen) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emu.Write(titleRe.ReplaceAll(b, nil))
	return len(b), nil
}

// cursor is the terminal's own cursor (shown or not, its shape), its row's
// text before it and from it on, and how many cells are drawn in reverse
// video, as a cursor drawn by the program is.
func (s *termScreen) cursor() (shown bool, shape vt.CursorStyle, before, from string, drawn int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pos := s.emu.CursorPosition()
	var a, b strings.Builder
	for y := 0; y < s.emu.Height(); y++ {
		for x := 0; x < s.emu.Width(); x++ {
			c := s.emu.CellAt(x, y)
			if c == nil {
				continue
			}
			if c.Style.Attrs&uv.AttrReverse != 0 {
				drawn++
			}
			if y == pos.Y && x < pos.X {
				a.WriteString(c.Content)
			} else if y == pos.Y {
				b.WriteString(c.Content)
			}
		}
	}
	shape, _ = s.emu.CursorStyle()
	return !s.emu.CursorHidden(), shape, a.String(), strings.TrimRight(b.String(), " "), drawn
}

func (s *termScreen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emu.String()
}

// oneCursor waits until the only cursor on screen is the terminal's, in its
// own shape, between the texts before and from.
func (r *tuiRun) oneCursor(what, before, from string) {
	r.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		shown, shape, b, f, drawn := r.pty.term.cursor()
		if shown && shape == vt.CursorBlock && drawn == 0 && strings.HasSuffix(b, before) && f == from {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s: cursor shown=%v shape=%v, before %q, from %q, %d drawn\n%s", what, shown, shape, b, f, drawn, r.pty.term.text())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The real binary on a pseudo-terminal shows one cursor, the terminal's, in
// the cell where typing goes: also after something shows it again, and after
// an editor and karya connect, with the cursor left hidden, elsewhere and as
// a bar.
func TestOneCursorOnTheTerminal(t *testing.T) {
	editor := filepath.Join(t.TempDir(), "ed")
	mess := "\x1b[?25l\x1b[6 q\x1b[3;3H"
	if err := os.WriteFile(editor, []byte("#!/bin/sh\nprintf '"+mess+"'\nprintf 'from the editor' > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "cursor", "VISUAL="+editor)
	const placeholder = "Ask anything, or / for commands"
	r.oneCursor("start", "┃  › ", placeholder)
	io.WriteString(r.keys, "hello 日本 😀")
	r.oneCursor("typed", "› hello 日本 😀", "")
	io.WriteString(r.keys, "\x1b[D\x1b[D")
	r.oneCursor("moved left", "› hello 日本", " 😀")

	r.pty.term.Write([]byte("\x1b[?25h")) // as a multiplexer may when it reattaches a pane
	r.oneCursor("shown again", "› hello 日本", " 😀")
	io.WriteString(r.keys, "!")
	r.oneCursor("typed on", "› hello 日本!", " 😀")
	if in := r.state().Input; in != "hello 日本! 😀" {
		t.Errorf("ctl read input %q", in)
	}
	if s := r.screen(); !strings.Contains(s, "› hello 日本! 😀") {
		t.Errorf("ctl read screen lacks the input:\n%s", s)
	}

	io.WriteString(r.keys, "\x05") // ctrl+e: the external editor
	r.oneCursor("after the editor", "› from the editor", "")
	r.must("key", "ctrl+p")
	r.oneCursor("picker", "│ › ", "type to search"+strings.Repeat(" ", 97)+"│")
	r.must("key", "esc")
	r.oneCursor("picker closed", "› from the editor", "")

	r.must("key", "ctrl+u")
	r.oneCursor("cleared", "› ", placeholder)
	io.WriteString(r.keys, "/connect fake")
	r.oneCursor("connect typed", "› /connect fake", "")
	io.WriteString(r.keys, "\r")
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(r.pty.term.text(), "press enter to return") {
		if time.Now().After(deadline) {
			t.Fatalf("karya connect never ran:\n%s", r.pty.term.text())
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.pty.term.Write([]byte(mess))
	io.WriteString(r.keys, "\r")
	r.oneCursor("after connect", "› ", placeholder)
}
