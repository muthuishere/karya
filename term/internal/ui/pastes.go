package ui

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// Pastes are shown in the input as short tokens, "[Image #1]" or
// "[Pasted text #2 +15 lines]", so a big paste or a long temp path does not
// fill the box. The prompt sent to the server has every token replaced by
// what it stands for: the full text, or the image's file path.

const (
	// collapseLines / collapseChars: a pasted text this big becomes a token.
	collapseLines = 4
	collapseChars = 800
)

var pasteTokenRe = regexp.MustCompile(`\[(?:Image|Pasted text) #(\d+)(?: \+\d+ lines)?\]`)

var imageExtRe = regexp.MustCompile(`(?i)\.(png|jpe?g|gif|webp)$`)

type pastes struct {
	n     int
	items map[string]string // token -> content

	reads   int             // clipboard reads started, to number their placeholders
	waiting map[string]bool // placeholders of the reads still running
}

func (p *pastes) add(token func(int) string, content string) string {
	if p.items == nil {
		p.items = map[string]string{}
	}
	p.n++
	t := token(p.n)
	p.items[t] = content
	return t
}

// image returns the token for an image file. It stands for the absolute path
// in quotes: the server attaches a quoted image wherever it is in the prompt,
// even with a word typed right against it.
func (p *pastes) image(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	q := `"`
	if strings.Contains(path, q) {
		q = "'"
	}
	return p.add(func(n int) string { return fmt.Sprintf("[Image #%d]", n) }, q+path+q)
}

// pasting returns the placeholder shown while the clipboard is being read.
// It stands for nothing: pasteLanded replaces it with what was read.
func (p *pastes) pasting() string {
	if p.waiting == nil {
		p.waiting = map[string]bool{}
	}
	p.reads++
	t := fmt.Sprintf("[Pasting #%d…]", p.reads)
	p.waiting[t] = true
	return t
}

// text returns the token for a long paste, or the paste itself when short.
func (p *pastes) text(s string) string {
	lines := strings.Count(s, "\n") + 1
	if lines < collapseLines && len(s) < collapseChars {
		return s
	}
	return p.add(func(n int) string { return fmt.Sprintf("[Pasted text #%d +%d lines]", n, lines) }, s)
}

// expand replaces every token still in s with its content.
func (p *pastes) expand(s string) string {
	if len(p.items) == 0 {
		return s
	}
	return pasteTokenRe.ReplaceAllStringFunc(s, func(t string) string {
		if c, ok := p.items[t]; ok {
			return c
		}
		return t
	})
}

// droppedImage reports the path when a paste is one image file: a file
// dragged onto the terminal, or an image a terminal or multiplexer saved and
// named for us, as a plain, quoted or shell-escaped path, "@path" or a
// file:// URL.
func droppedImage(s string) (string, bool) {
	t := unquote(strings.TrimSpace(s))
	if strings.Contains(t, "\n") {
		return "", false
	}
	if p, ok := imageFile(t); ok {
		return p, true
	}
	t = unquote(strings.TrimPrefix(t, "@"))
	if rest, ok := strings.CutPrefix(t, "file://"); ok {
		t = strings.TrimPrefix(rest, "localhost")
		if d, err := url.PathUnescape(t); err == nil {
			if p, ok := imageFile(d); ok {
				return p, true
			}
		}
	}
	return imageFile(t)
}

func unquote(s string) string { return strings.Trim(s, `"'`) }

var shellEscapeRe = regexp.MustCompile(`\\(.)`)

// imageFile returns the image file p names, as written or with a shell's
// backslash escapes taken out.
func imageFile(p string) (string, bool) {
	for _, c := range []string{p, shellEscapeRe.ReplaceAllString(p, "$1")} {
		if !imageExtRe.MatchString(c) {
			continue
		}
		if st, err := os.Stat(c); err == nil && st.Mode().IsRegular() {
			return c, true
		}
	}
	return "", false
}

// cursorAt is the cursor's place in the composer, in runes from the start.
func (m *Model) cursorAt() int {
	at := m.comp.Column()
	for _, l := range strings.Split(m.comp.Value(), "\n")[:m.comp.Line()] {
		at += len([]rune(l)) + 1
	}
	return at
}

// setInput replaces the composer's text and puts the cursor at rune at.
func (m *Model) setInput(v []rune, at int) {
	before := strings.Split(string(v[:at]), "\n")
	m.comp.SetValue(string(v))
	for m.comp.Line() >= len(before) {
		m.comp.CursorUp()
	}
	m.comp.SetCursorColumn(len([]rune(before[len(before)-1])))
}

// spaced is s with a space in front when it would touch the word before the
// cursor.
func (m *Model) spaced(s string) string {
	return spaceAfter([]rune(m.comp.Value())[:m.cursorAt()], s)
}

func spaceAfter(before []rune, s string) string {
	if n := len(before); n > 0 && before[n-1] != ' ' && before[n-1] != '\n' {
		return " " + s
	}
	return s
}

// waitingPaste reports whether the prompt holds a paste still being read.
func (m *Model) waitingPaste() bool {
	for tok := range m.pastes.waiting {
		if strings.Contains(m.comp.Value(), tok) {
			return true
		}
	}
	return false
}

// pasteLanded puts what ctrl+v read where its placeholder is, leaving the
// cursor where the user has it, and sends the prompt if enter was pressed
// meanwhile.
func (m *Model) pasteLanded(msg pastedPathMsg) tea.Cmd {
	delete(m.pastes.waiting, msg.token)
	v, cur := []rune(m.comp.Value()), m.cursorAt()
	at, end := cur, cur
	if msg.token != "" {
		i := strings.Index(m.comp.Value(), msg.token)
		if i < 0 { // the user deleted it
			if msg.path != "" || msg.text != "" {
				m.tr.addNote("paste dropped: its placeholder was removed before the clipboard was read")
			}
			return nil
		}
		at = len([]rune(m.comp.Value()[:i]))
		end = at + len([]rune(msg.token))
	}
	var ins string
	failed := false
	switch {
	case msg.err != nil:
		m.tr.addErr(msg.err.Error())
		failed = true
	case msg.path == "" && msg.text != "":
		ins = m.pastes.text(normalizePaste(msg.text))
	case msg.path == "":
		m.tr.addNote("clipboard is empty")
		failed = true
	case imageExtRe.MatchString(msg.path):
		ins = spaceAfter(v[:at], m.pastes.image(msg.path)) + " "
	case strings.ContainsAny(msg.path, " \t"):
		ins = spaceAfter(v[:at], `"`+msg.path+`"`) + " "
	default:
		ins = spaceAfter(v[:at], msg.path) + " "
	}
	in := []rune(ins)
	switch {
	case cur >= end:
		cur += len(in) - (end - at)
	case cur > at:
		cur = at + len(in)
	}
	m.setInput(append(append(append([]rune(nil), v[:at]...), in...), v[end:]...), cur)
	if m.sendOnPaste && !m.waitingPaste() {
		m.sendOnPaste = false
		if !failed { // a prompt whose paste failed stays, for the user to look at
			_, cmd := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
			return cmd
		}
	}
	return nil
}
