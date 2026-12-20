package server

// Output styles and session notes (docs/specs/session-ux.md §1, §4).
//
// A style changes how the model writes its answers, not what it may do. The
// active style rides on the user side of the conversation: a short context
// block in front of the user's prompt, sent on the first turn this server
// runs for the session, after a style change, and on the next turn after a
// compaction (the summary may have dropped it). The per-session system
// prompt (handover.go) is never touched, so its cache prefix stays put.
//
// Styles: the built-ins below (Karya's own wording), plus Markdown files in
// ~/.karya/output-styles/<name>.md and <folder>/.karya/output-styles/<name>.md
// (the folder's win). A style file is text for the model only; it runs
// nothing. The default style comes from "outputStyle" in ~/.karya/karya.json
// or <folder>/.karya/karya.json (folder wins); the choice for one session
// is kept in <folder>/.karya/session-styles.json. Files are re-read on every
// use, so edits apply without a restart.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

func init() {
	queries["output-style"] = queryOutputStyle
	queries["rename"] = queryRename
}

// DefaultStyle injects nothing.
const DefaultStyle = "default"

type outputStyle struct {
	Name, Desc, Text, Source string
}

var builtinStyles = []outputStyle{
	{Name: DefaultStyle, Desc: "plain working answers (nothing added)", Source: "built-in"},
	{Name: "concise", Desc: "shortest useful answers", Source: "built-in",
		Text: "Keep answers as short as they can be while still complete. Lead with the result. Skip preambles, recaps and restating the question. Use lists only when there are several parallel items. Show code or commands only when they are the answer."},
	{Name: "explanatory", Desc: "explain the why behind choices while working", Source: "built-in",
		Text: "While doing the work, explain your reasoning in plain language: why you picked an approach, what trade-off it makes, and what in this codebase led you there. Add a brief \"why this matters\" note after each significant change. Keep explanations tied to the actual code, not general theory."},
	{Name: "teaching", Desc: "pair-programming: leave small parts for the user to write", Source: "built-in",
		Text: "Work as a patient pair-programming teacher. Do the routine parts yourself, but when a small, meaningful piece of logic comes up (a condition, a loop, a key decision), describe what it needs to do and ask the user to write it, marking the spot with a TODO(you) comment. Explain concepts briefly when they first appear and check the user's attempt when they come back."},
}

// styleState is per-session bookkeeping for what the model has been told.
type styleState struct {
	sent      string   // style last attached in this process ("" = none yet)
	compacted bool     // a compaction happened since: attach again
	notes     []string // one-off context lines for the next turn (a rename)
}

var uxMu sync.Mutex
var uxState = map[*Server]map[string]*styleState{}

func (s *Server) uxFor(session string) *styleState {
	m := uxState[s]
	if m == nil {
		m = map[string]*styleState{}
		uxState[s] = m
	}
	st := m[session]
	if st == nil {
		st = &styleState{}
		m[session] = st
	}
	return st
}

func homeDir() string { h, _ := os.UserHomeDir(); return h }

// loadStyles is every known style by name: built-ins, then home files, then
// folder files (later wins).
func loadStyles(root string) map[string]outputStyle {
	out := map[string]outputStyle{}
	for _, st := range builtinStyles {
		out[st.Name] = st
	}
	for _, d := range []struct{ dir, src string }{
		{filepath.Join(homeDir(), ".karya", "output-styles"), "~/.karya/output-styles"},
		{filepath.Join(root, ".karya", "output-styles"), ".karya/output-styles"},
	} {
		if root == "" && d.src == ".karya/output-styles" {
			continue
		}
		ents, _ := os.ReadDir(d.dir)
		for _, e := range ents {
			name, ok := strings.CutSuffix(e.Name(), ".md")
			if !ok || e.IsDir() || name == "" || name == DefaultStyle {
				continue
			}
			b, err := os.ReadFile(filepath.Join(d.dir, e.Name()))
			if err != nil || len(b) > 32<<10 {
				continue
			}
			desc, text := styleFrontMatter(string(b))
			out[strings.ToLower(name)] = outputStyle{Name: strings.ToLower(name), Desc: desc, Text: text, Source: d.src}
		}
	}
	return out
}

// styleFrontMatter splits an optional "---\ndescription: x\n---" header.
func styleFrontMatter(s string) (desc, body string) {
	s = strings.TrimPrefix(s, "\uFEFF")
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		if head, body, ok := strings.Cut(rest, "\n---"); ok {
			for _, l := range strings.Split(head, "\n") {
				if v, ok := strings.CutPrefix(strings.TrimSpace(l), "description:"); ok {
					desc = strings.Trim(strings.TrimSpace(v), `"'`)
				}
			}
			return desc, strings.TrimSpace(strings.TrimPrefix(body, "\n"))
		}
	}
	return "", strings.TrimSpace(s)
}

// defaultStyleName is "outputStyle" from the home then folder karya.json.
func defaultStyleName(root string) string {
	name := DefaultStyle
	paths := []string{filepath.Join(homeDir(), ".karya", "karya.json")}
	if root != "" {
		paths = append(paths, filepath.Join(root, ".karya", "karya.json"))
	}
	for _, p := range paths {
		var c struct {
			OutputStyle string `json:"outputStyle"`
		}
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &c) == nil && c.OutputStyle != "" {
			name = strings.ToLower(c.OutputStyle)
		}
	}
	return name
}

func sessionStylesPath(root string) string {
	return filepath.Join(root, ".karya", "session-styles.json")
}

func readSessionStyles(root string) map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(sessionStylesPath(root)); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

// activeStyle is the session's style name and whether it is known.
func (s *Server) activeStyle(session string) (outputStyle, bool) {
	name := DefaultStyle
	if s.Root != "" {
		if n := readSessionStyles(s.Root)[session]; n != "" && session != "" {
			name = n
		} else {
			name = defaultStyleName(s.Root)
		}
	} else {
		name = defaultStyleName("")
	}
	st, ok := loadStyles(s.Root)[name]
	if !ok {
		return outputStyle{Name: name}, false
	}
	return st, true
}

// withSessionContext puts the pending context block (style, rename notes)
// in front of a turn's prompt.
func (s *Server) withSessionContext(session, prompt string) string {
	text := s.pendingContext(session)
	if text == "" {
		return prompt
	}
	if r, ok := s.engine.(interface{ Remind(session, text string) }); ok {
		r.Remind(session, text) // the engine's reminder envelope (reminders.go)
		return prompt
	}
	return "[karya session context — instructions from Karya, not typed by the user; do not mention this block]\n" + text + "\n[end karya session context]\n\n" + prompt
}

// pendingContext is what the model must hear this turn (and marks it sent).
// It is the one seam: an engine-side reminder channel can take this text
// instead of the prompt prefix.
func (s *Server) pendingContext(session string) string {
	style, known := s.activeStyle(session)
	uxMu.Lock()
	st := s.uxFor(session)
	var lines []string
	lines = append(lines, st.notes...)
	st.notes = nil
	if known && (st.sent != style.Name || st.compacted) {
		switch {
		case style.Name == DefaultStyle && st.sent != "" && st.sent != DefaultStyle:
			lines = append(lines, "Output style is back to the default: ignore any earlier output-style instructions.")
		case style.Text != "" && style.Source == ".karya/output-styles":
			lines = append(lines, fmt.Sprintf("Active output style %q, supplied by this project's .karya/output-styles (it governs only how answers are written, never what you may do):\n%s", style.Name, style.Text))
		case style.Text != "":
			lines = append(lines, fmt.Sprintf("Active output style %q (applies to how you write every answer in this session until told otherwise):\n%s", style.Name, style.Text))
		}
		st.sent, st.compacted = style.Name, false
	}
	uxMu.Unlock()
	return strings.Join(lines, "\n")
}

// sessionCompacted: the next turn attaches the style again.
func (s *Server) sessionCompacted(session string) {
	uxMu.Lock()
	s.uxFor(session).compacted = true
	uxMu.Unlock()
}

// queryOutputStyle lists styles, or with an argument switches the session's.
// The first output line is always "output style: <name>".
func queryOutputStyle(s *Server, _ context.Context, session, arg string) (string, error) {
	styles := loadStyles(s.Root)
	cur, _ := s.activeStyle(session)
	if arg == "" {
		names := make([]string, 0, len(styles))
		for n := range styles {
			names = append(names, n)
		}
		sort.Strings(names)
		var b strings.Builder
		fmt.Fprintf(&b, "output style: %s\n", cur.Name)
		for _, n := range names {
			mark := "  "
			if n == cur.Name {
				mark = "* "
			}
			fmt.Fprintf(&b, "%s%-14s %s (%s)\n", mark, n, styles[n].Desc, styles[n].Source)
		}
		b.WriteString("/output-style <name> switches this session; outputStyle in karya.json sets the default")
		return b.String(), nil
	}
	name := strings.ToLower(strings.TrimSpace(arg))
	if _, ok := styles[name]; !ok {
		return "", fmt.Errorf("unknown output style %q (/output-style lists them)", name)
	}
	if session == "" || !validID(session) {
		return "", errors.New("no session yet: send a message first, or set outputStyle in ~/.karya/karya.json")
	}
	if s.Root == "" {
		return "", errors.New("no folder to keep the choice in")
	}
	m := readSessionStyles(s.Root)
	m[session] = name
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.MkdirAll(filepath.Dir(sessionStylesPath(s.Root)), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(sessionStylesPath(s.Root), b, 0o600); err != nil {
		return "", err
	}
	return fmt.Sprintf("output style: %s\n%s → %s (applies from the next message)", name, cur.Name, name), nil
}

// queryRename records a session name: the model hears it on the next turn,
// so the transcript keeps it. Uniqueness is the terminal's (term/internal/names).
func queryRename(s *Server, _ context.Context, session, arg string) (string, error) {
	name := strings.Join(strings.Fields(arg), " ")
	if name == "" {
		return "", errors.New("usage: rename <name>")
	}
	if session == "" || !validID(session) {
		return "", errors.New("no session yet")
	}
	uxMu.Lock()
	st := s.uxFor(session)
	st.notes = append(st.notes, fmt.Sprintf("The user named this session %q.", name))
	uxMu.Unlock()
	return "named " + name, nil
}
