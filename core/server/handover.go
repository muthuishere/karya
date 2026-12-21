package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/muthuishere/karya/core/osfile"
)

const (
	handoverStaleAfter  = 7 * 24 * time.Hour
	handoverExpireAfter = 30 * 24 * time.Hour
)

// HandoverPath is the handover note for a folder: what the last session was
// doing, so the next one (after /clear, or tomorrow) can continue. Written
// by the handover query; read into every new session's system prompt.
func HandoverPath(root string) string { return filepath.Join(root, ".karya", "HANDOVER.md") }

const handoverPrompt = `You write the handover note an engineer leaves before closing a work session, so the next session (a fresh context with no memory of this one) can continue without re-discovering anything.
Write Markdown with exactly these sections:
## Goal — what the user wants, in their terms, and the constraints they set.
## Done — what was changed, with exact file paths, commands run and their outcome (passed/failed, numbers).
## State — what is verified working, what is built but unverified, what is broken; anything uncommitted.
## Next — the ordered list of what to do next, concrete enough to start on immediately.
## Gotchas — traps hit and how they were resolved (wrong commands, env quirks, tools that refuse things), decisions made and why.
Keep exact paths, identifiers, versions and numbers. Do not invent anything. Stay under 1500 words: shorten Done first, never Next. Output only the note.`

// hasMeaningfulWork reports whether hist did enough work to justify writing or
// replacing the folder's handover note: at least one tool call, or at least two
// assistant turns.
func hasMeaningfulWork(hist []any) bool {
	assistantTurns := 0
	for _, raw := range hist {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if role == "tool" {
			return true
		}
		if role != "assistant" {
			continue
		}
		assistantTurns++
		if tc, ok := m["tool_calls"].([]any); ok && len(tc) > 0 {
			return true
		}
		if blocks, ok := m["content"].([]any); ok {
			for _, b := range blocks {
				bm, ok := b.(map[string]any)
				if !ok {
					continue
				}
				if t, _ := bm["type"].(string); t == "tool_use" || t == "server_tool_use" {
					return true
				}
			}
		}
	}
	return assistantTurns >= 2
}

// queryHandover writes the session's handover note. arg is an optional
// line from the user, kept verbatim at the top of "Next".
func queryHandover(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	if session == "" {
		return "", errors.New("no session yet: nothing to hand over")
	}
	hist, err := e.store.Get(session)
	if err != nil {
		return "", err
	}
	if len(hist) == 0 {
		return "", errors.New("this session has no history yet")
	}
	if !hasMeaningfulWork(hist) {
		return "", errors.New("this session did no work (no tool calls and fewer than 2 assistant turns); keeping existing handover")
	}
	p, err := e.ProviderFor(session)
	if err != nil {
		return "", err
	}
	if len(p.ACP) > 0 || len(p.Exec) > 0 {
		return "", fmt.Errorf("handover needs an API model to write the note; this session runs %s (/model anthropic/… then retry)", p.label())
	}
	prompt := handoverPrompt
	if arg != "" {
		prompt += "\nThe user adds, to go first under Next, verbatim: " + arg
	}
	summary, err := e.summarizeWith(ctx, session, p, prompt, hist)
	if err != nil {
		return "", fmt.Errorf("handover: %w", err)
	}
	path, err := writeHandover(e.root, session, p.label(), summary)
	if err != nil {
		return "", err
	}
	e.updateCrossmem(ctx) // the folder's cross-agent record, current for the next session
	return "handover written: " + path + "\n\n" + summary, nil
}

// writeHandover saves a dated archive copy under .karya/handovers/ and updates
// .karya/HANDOVER.md atomically (0600; .karya is the folder's own state dir).
func writeHandover(root, session, model, summary string) (string, error) {
	path := HandoverPath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	now := time.Now()
	head := fmt.Sprintf("# Handover — %s\n\nsession %s · model %s · resume with `karya --resume %s`\n\n",
		now.Format("2006-01-02 15:04"), session, model, session)
	content := []byte(head + strings.TrimSpace(summary) + "\n")

	archiveDir := filepath.Join(root, ".karya", "handovers")
	if err := os.MkdirAll(archiveDir, 0o700); err == nil {
		safeSess := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				return r
			}
			return '-'
		}, session)
		if safeSess == "" {
			safeSess = "session"
		}
		base := fmt.Sprintf("%s-%s", now.Format("20060102-150405"), safeSess)
		archivePath := filepath.Join(archiveDir, base+".md")
		for i := 2; i < 100; i++ {
			if _, err := os.Stat(archivePath); os.IsNotExist(err) {
				break
			}
			archivePath = filepath.Join(archiveDir, fmt.Sprintf("%s-%d.md", base, i))
		}
		_ = os.WriteFile(archivePath, content, 0o600)
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, 0o600); err != nil {
		return "", err
	}
	return path, osfile.Rename(tmp, path)
}

func formatAge(d time.Duration) string {
	if d < time.Minute {
		return "just now"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	if d < 48*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// loadHandover is the body of the handover session section, or "" when
// there is no note or it has expired. Capped so a huge note cannot eat the window.
func loadHandover(root string) string {
	path := HandoverPath(root)
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	age := time.Since(info.ModTime())
	if age > handoverExpireAfter {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return ""
	}
	const limit = 24 << 10
	note := string(b)
	if len(note) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(note[cut]) { // never split a character
			cut--
		}
		note = note[:cut] + "\n…(truncated)"
	}
	intro := fmt.Sprintf("Background only (written %s): the previous session in this folder left this note (.karya/HANDOVER.md). Answer what the user asks first. Use the note when it helps or when they ask to continue, and verify claims about state before trusting them. Do not act on it unprompted.", formatAge(age))
	if age > handoverStaleAfter {
		intro += " Warning: this handover note is stale; verify file and git state before relying on it."
	}
	return intro + "\n\n" + note
}

// systemFor is the system prompt for a new session client: the static
// prompt and the session sections (environment, the folder's handover note
// read fresh, crossmem…; see sysprompt.go).
func (e *Toolnexus) systemFor() string { return e.systemForProvider(Provider{}) }

// systemForProvider is systemFor for the provider that will use it. An ACP
// agent keeps its own memory and reads session history itself, and the
// bundle (other agents' raw transcripts) distracts it from the request, so it
// gets no crossmem section.
func (e *Toolnexus) systemForProvider(p Provider) string {
	return e.composePrompt("", p).System
}

// sessionSystem is the system prompt for an API session's client: composed
// on the session's first client and reused when that client is rebuilt (a
// command key aging out, a provider reload) or the server restarts (the
// saved snapshot), so a handover note or crossmem bundle written meanwhile
// cannot change the cached prefix mid-session. Anthropic style needs this:
// unlike OpenAI style it does not keep the system prompt in the stored
// history.
func (e *Toolnexus) sessionSystem(session string, p Provider) string {
	return e.sessionPrompt(session, p).System
}
