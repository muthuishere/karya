// Package sysprompt composes Karya's system prompt from named sections.
//
// A prompt has two parts split at a boundary: static sections, the same
// for every session this server runs (behaviour, rules, the tool guide), and
// session sections, built once when a session starts (environment, handover
// note, other agents' records, memory). Keeping the static part first and
// byte-stable lets a provider's prompt cache share it across sessions; the
// session part is pinned by the server so it stays stable within a session.
//
// The package has no engine dependency, so the loader, the server and the
// terminal-free tests can all use it.
package sysprompt

import (
	"fmt"
	"strings"
)

// Scope says which side of the boundary a section sits on.
type Scope int

const (
	Static  Scope = iota // same for every session of this server
	Session              // built when a session starts, then pinned
)

// Section is one named part of the prompt.
type Section struct {
	ID      string
	Heading string // display heading; "" = Headings[ID], and none when that is empty too
	Scope   Scope
	Body    string
}

// Headings maps section ids to their display headings, so callers name a
// section by id and the rendered prompt stays consistent.
var Headings = map[string]string{
	"intro":              "",
	"working":            "How you work",
	"doing_tasks":        "Doing the task",
	"tools":              "Tools",
	"actions":            "Risky actions",
	"tone":               "Talking to the user",
	"context_management": "Long sessions",
	"rules":              "Project rules",
	"environment":        "Environment",
	"handover":           "Handover from the previous session",
	"crossmem":           "Recent sessions in this folder (crossmem)",
	"memory":             "Memory",
	"output_style":       "Output style",
	"hooks":              "Hook context",
	"append":             "Additional instructions",
}

// HeadingOf is the section's display heading.
func (s Section) HeadingOf() string {
	if s.Heading != "" {
		return s.Heading
	}
	return Headings[s.ID]
}

// Render is "# Heading\n\nbody", the body alone when there is no heading,
// or "" when the body is blank (a section with nothing to say is left out).
func (s Section) Render() string {
	body := strings.Trim(s.Body, "\n")
	if strings.TrimSpace(body) == "" {
		return ""
	}
	if h := s.HeadingOf(); h != "" {
		return "# " + h + "\n\n" + body
	}
	return body
}

// Join renders sections in order, blank ones left out, separated by a blank
// line.
func Join(secs []Section) string {
	var parts []string
	for _, s := range secs {
		if r := s.Render(); r != "" {
			parts = append(parts, r)
		}
	}
	return strings.Join(parts, "\n\n")
}

// Validate checks that every non-blank session section renders under its
// own "# heading": the first-user-message mode moves session sections out of
// the system prompt and the model tells them apart by that heading.
func Validate(secs []Section) error {
	for _, s := range secs {
		if s.Scope != Session || strings.TrimSpace(s.Body) == "" {
			continue
		}
		if s.HeadingOf() == "" {
			return fmt.Errorf("session section %q has no heading", s.ID)
		}
	}
	return nil
}

// Split separates sections by scope, keeping their order.
func Split(secs []Section) (static, session []Section) {
	for _, s := range secs {
		if s.Scope == Static {
			static = append(static, s)
		} else {
			session = append(session, s)
		}
	}
	return static, session
}
