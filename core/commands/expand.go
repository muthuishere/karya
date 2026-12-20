package commands

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// SplitArgs splits argument text like a shell would, minus expansion:
// whitespace separates, "double" and 'single' quotes group, and a
// backslash escapes the next character outside single quotes.
func SplitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	in, quote, esc := false, rune(0), false
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc, in = false, true
		case r == '\\' && quote != '\'':
			esc = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, in = r, true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if esc {
		cur.WriteRune('\\')
		in = true
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

// placeholder matches, in one pass: \$ (escape), $ARGUMENTS[n],
// $ARGUMENTS, ${name}, $name and $n.
var placeholder = regexp.MustCompile(`\\\$|\$ARGUMENTS\[(\d+)\]|\$ARGUMENTS\b|\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*|\d+)`)

// Expand turns c and the typed argument text into the prompt sent to the
// model:
//
//   - \$ is a literal $;
//   - $ARGUMENTS is the whole argument text, $ARGUMENTS[n] the nth argument
//     (0-based), $1… the nth (1-based), $<name> the argument at that name's
//     position in argument-names; a missing argument expands to "";
//   - when the body uses none of them, non-empty arguments are appended on
//     a new line, so they are never lost;
//   - $words that are none of these (e.g. $HOME in a shell snippet) stay.
//
// The result may not exceed MaxExpanded characters.
func Expand(c Command, args string) (string, error) {
	args = strings.TrimSpace(args)
	argv := SplitArgs(args)
	at := func(i int) string {
		if i >= 0 && i < len(argv) {
			return argv[i]
		}
		return ""
	}
	pos := map[string]int{}
	for i, n := range c.ArgumentNames {
		pos[n] = i
	}
	used := false
	out := placeholder.ReplaceAllStringFunc(c.Body, func(m string) string {
		if m == `\$` {
			return "$"
		}
		sm := placeholder.FindStringSubmatch(m)
		switch {
		case sm[1] != "": // $ARGUMENTS[n]
			used = true
			n, _ := strconv.Atoi(sm[1])
			return at(n)
		case m == "$ARGUMENTS":
			used = true
			return args
		case sm[2] != "": // ${name}
			if i, ok := pos[sm[2]]; ok {
				used = true
				return at(i)
			}
			return m
		case isNumeric(sm[3]): // $1
			used = true
			n, _ := strconv.Atoi(sm[3])
			return at(n - 1)
		default: // $name
			if i, ok := pos[sm[3]]; ok {
				used = true
				return at(i)
			}
			return m
		}
	})
	if !used && args != "" {
		out += "\n\n" + args
	}
	if n := utf8.RuneCountInString(out); n > MaxExpanded {
		return "", fmt.Errorf("/%s: the expanded prompt is %d characters; the limit is %d. Pass less text, or point the command at a file to read", c.Name, n, MaxExpanded)
	}
	return out, nil
}
