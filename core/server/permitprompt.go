package server

import (
	"fmt"
	"maps"
	"strings"
	"unicode"
)

// allowPrompt is the permission question for a tool call: the command, path
// or URL as plain text, then any other arguments as JSON. Nothing is left out
// without a sign, since this is what the user approves.
func allowPrompt(tool string, args map[string]any) string {
	for _, k := range []string{"command", "path", "url"} {
		v, ok := args[k].(string)
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		text := "Allow " + tool + "? " + clip(visible(v), 1000)
		rest := maps.Clone(args)
		delete(rest, k)
		if len(rest) > 0 {
			text += "  " + clip(argsText(rest), 300)
		}
		return text
	}
	return fmt.Sprintf("Allow %s %s?", tool, clip(argsText(args), 300))
}

// visible writes control and invisible characters as escapes: an approved
// text must not be able to hide or repaint part of itself.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
