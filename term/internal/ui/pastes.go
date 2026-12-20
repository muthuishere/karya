package ui

import (
	"fmt"
	"os"
	"regexp"
	"strings"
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

// image returns the token for an image file.
func (p *pastes) image(path string) string {
	if strings.ContainsAny(path, " \t") {
		path = `"` + path + `"`
	}
	return p.add(func(n int) string { return fmt.Sprintf("[Image #%d]", n) }, path)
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

// droppedImage reports the path when a paste is one image file, as a
// terminal pastes a file dragged onto it.
func droppedImage(s string) (string, bool) {
	t := strings.TrimSpace(s)
	t = strings.Trim(t, `"'`)
	t = strings.ReplaceAll(t, `\ `, " ") // shell-escaped spaces from drag and drop
	if strings.Contains(t, "\n") || !imageExtRe.MatchString(t) {
		return "", false
	}
	if st, err := os.Stat(t); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return t, true
}
