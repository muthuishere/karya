package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// exportResultMax is how much of one tool result an export keeps.
const exportResultMax = 2000

// Export writes the session's conversation as Markdown to path (relative to
// the folder; empty = karya-session-<short id>.md) and reports the file and
// how many messages it holds. System messages are left out.
func (e *Toolnexus) Export(session, path string) (string, int, error) {
	hist, err := e.store.Get(session)
	if err != nil {
		return "", 0, err
	}
	md, n := exportMarkdown(session, e.ModelFor(session), time.Now(), hist)
	if n == 0 {
		return "", 0, errors.New("export: this session has no messages yet")
	}
	if path == "" {
		path = "karya-session-" + shortID(session) + ".md"
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(e.root, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", 0, fmt.Errorf("export: %w", err)
	}
	if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
		return "", 0, fmt.Errorf("export: %w", err)
	}
	return path, n, nil
}

// exportMarkdown renders a history (either provider dialect) as Markdown and
// counts the messages it wrote.
func exportMarkdown(session, model string, at time.Time, hist []any) (string, int) {
	var body strings.Builder
	title, n := "", 0
	for _, m := range hist {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		var parts []string
		head := ""
		switch mm["role"] {
		case "user":
			if isHarnessNote(mm) {
				continue // a harness's meter or note, not the user's words
			}
			if isToolResultMsg(mm) {
				for _, b := range blocksOf(mm) {
					if b["type"] == "tool_result" {
						parts = append(parts, exportResult(b["content"]))
					}
				}
				break
			}
			head = "## User"
			if t := promptText(mm); t != "" {
				parts = append(parts, t)
				if title == "" {
					title = oneLine(t, 80)
				}
			}
		case "assistant":
			head = "## Assistant"
			if t := promptText(mm); t != "" {
				parts = append(parts, t)
			}
			for _, b := range blocksOf(mm) { // Anthropic style
				if b["type"] == "tool_use" || b["type"] == "server_tool_use" {
					name, _ := b["name"].(string)
					parts = append(parts, exportCall(name, b["input"]))
				}
			}
			calls, _ := mm["tool_calls"].([]any) // OpenAI style
			for _, c := range calls {
				cm, _ := c.(map[string]any)
				fn, _ := cm["function"].(map[string]any)
				name, _ := fn["name"].(string)
				parts = append(parts, exportCall(name, fn["arguments"]))
			}
		case "tool":
			parts = append(parts, exportResult(mm["content"]))
		}
		if len(parts) == 0 {
			continue
		}
		n++
		if head != "" {
			body.WriteString(head + "\n\n")
		}
		body.WriteString(strings.Join(parts, "\n\n") + "\n\n")
	}
	if title == "" {
		title = "Karya session"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n- session: `%s`\n- exported: %s\n", title, session, at.Format("2006-01-02 15:04 MST"))
	if model != "" {
		fmt.Fprintf(&b, "- model: %s\n", model)
	}
	fmt.Fprintf(&b, "- messages: %d\n\n", n)
	b.WriteString(body.String())
	return b.String(), n
}

// exportCall is one tool call: its name and its arguments on one line.
func exportCall(name string, args any) string {
	s, ok := args.(string) // OpenAI sends the arguments as a JSON string
	if !ok {
		b, _ := json.Marshal(args)
		s = string(b)
	}
	return fmt.Sprintf("**Tool call** `%s` `%s`", name, strings.ReplaceAll(oneLine(s, 300), "`", "'"))
}

// exportResult is one tool result, clipped, as a quoted block.
func exportResult(content any) string {
	s, ok := content.(string)
	if !ok {
		s = promptText(map[string]any{"content": content})
	}
	s = strings.TrimSpace(s)
	if len(s) > exportResultMax {
		s = strings.ToValidUTF8(s[:exportResultMax], "") + fmt.Sprintf("\n... (%d more bytes)", len(s)-exportResultMax)
	}
	return "**Result**\n\n" + fence(s)
}

// fence wraps s in a code fence longer than any run of backticks inside it.
func fence(s string) string {
	f := "```"
	for strings.Contains(s, f) {
		f += "`"
	}
	return f + "\n" + s + "\n" + f
}

// queryExport is /export [path]: write the session as Markdown.
func queryExport(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	if session == "" {
		return "", errors.New("no session yet: nothing to export")
	}
	path, n, err := e.Export(session, strings.TrimSpace(arg))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("exported %d messages to %s", n, path), nil
}
