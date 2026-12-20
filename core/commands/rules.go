package commands

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Rule is one allowed-tools entry: a tool name, and optionally a pattern
// its main argument must match ("Bash(git *)": tool bash, pattern "git *").
type Rule struct {
	Tool    string // lower case
	Pattern string // "" = any arguments
}

func (r Rule) String() string {
	if r.Pattern == "" {
		return r.Tool
	}
	return r.Tool + "(" + r.Pattern + ")"
}

var ruleRe = regexp.MustCompile(`^([A-Za-z0-9_.:*-]+)(?:\((.*)\))?$`)

// ParseRules parses allowed-tools entries.
func ParseRules(entries []string) ([]Rule, error) {
	var out []Rule
	for _, e := range entries {
		m := ruleRe.FindStringSubmatch(strings.TrimSpace(e))
		if m == nil {
			return nil, fmt.Errorf("%q is not a tool rule (Name or Name(pattern))", e)
		}
		out = append(out, Rule{Tool: toolAlias(strings.ToLower(m[1])), Pattern: strings.TrimSpace(m[2])})
	}
	return out, nil
}

// toolAlias maps other agents' tool names onto Karya's, so a command file
// written for another CLI narrows the same tools here.
func toolAlias(n string) string {
	switch n {
	case "webfetch", "web_open": // web_open is the old name; the tool is web_fetch
		return "web_fetch"
	case "websearch":
		return "web_search"
	case "multiedit":
		return "edit"
	case "notebookedit":
		return "notebook_edit"
	}
	return n
}

// AlwaysAllowed are tools a narrowed turn may still call: they load
// schemas or instructions, or track the plan, and change nothing.
var AlwaysAllowed = []string{"tool_search", "todowrite", "skill", "skill_search"}

// Allows reports whether rules let tool run with args. No rules = no
// narrowing. The tool name is matched without case; "*" in a rule's tool
// matches any name. A pattern is a glob (* matches anything, ? one
// character) over the call's main argument; "prefix:*" is a prefix match.
func Allows(rules []Rule, tool string, args map[string]any) bool {
	if len(rules) == 0 {
		return true
	}
	tool = toolAlias(strings.ToLower(tool))
	for _, a := range AlwaysAllowed {
		if tool == a {
			return true
		}
	}
	for _, r := range rules {
		if ok, _ := path.Match(r.Tool, tool); !ok && r.Tool != tool {
			continue
		}
		if r.Pattern == "" || r.Pattern == "*" {
			return true
		}
		vs := mainArgs(tool, args)
		pat := r.Pattern
		if tool != "bash" {
			pat = filepath.ToSlash(pat) // paths are compared in slash form (Windows)
		}
		ok := len(vs) > 0
		for _, v := range vs {
			if !globMatch(pat, v) || (tool == "bash" && chained(v) && !chained(r.Pattern)) {
				ok = false // "git *" must not pass "git log; rm -rf ~"
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// chained reports shell syntax that runs more than the first command:
// ; & | newline, command substitution, redirection.
func chained(cmd string) bool {
	return strings.ContainsAny(cmd, ";&|\n`<>") || strings.Contains(cmd, "$(")
}

// mainArgs are the arguments a rule pattern is matched against; every one
// must match. A call names its target with one of command, file_path,
// path, notebook_path or url; when it sets several (a decoy "file_path"
// next to the "path" the tool really reads), all of them are checked.
// pattern or query count only when none of those is set. Paths are
// cleaned first, so "src/../../etc/passwd" is not under "src/".
func mainArgs(tool string, args map[string]any) []string {
	if tool == "bash" {
		if v, ok := args["command"].(string); ok {
			return []string{strings.TrimSpace(v)}
		}
		return nil
	}
	var out []string
	for _, k := range []string{"command", "file_path", "path", "notebook_path", "url"} {
		v, ok := args[k].(string)
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if k != "command" && k != "url" && v != "" {
			v = filepath.ToSlash(filepath.Clean(v))
		}
		out = append(out, v)
	}
	if len(out) > 0 {
		return out
	}
	for _, k := range []string{"pattern", "query"} {
		if v, ok := args[k].(string); ok {
			return []string{strings.TrimSpace(v)}
		}
	}
	return nil
}

// globMatch matches s against p, where * matches any run of characters
// (slashes and spaces included) and ? one character. "x:*" means "x"
// followed by anything (the older prefix form).
func globMatch(p, s string) bool {
	if strings.HasSuffix(p, ":*") {
		pre := strings.TrimSuffix(p, ":*")
		return strings.HasPrefix(s, pre)
	}
	var b strings.Builder
	b.WriteString(`(?s)^`)
	for _, r := range p {
		switch r {
		case '*':
			b.WriteString(`.*`)
		case '?':
			b.WriteString(`.`)
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString(`$`)
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(s)
}

// Describe lists rules for a denial message.
func Describe(rules []Rule) string {
	var parts []string
	for _, r := range rules {
		parts = append(parts, r.String())
	}
	return strings.Join(parts, ", ")
}
