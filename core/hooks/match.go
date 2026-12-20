package hooks

import (
	"fmt"
	"regexp"
	"strings"
)

// matches says whether the group applies to target (a tool name, a session
// source, an end reason, a compaction trigger). Plain names match without
// regard to case, so "Bash|Write" matches Karya's bash and write tools.
func (g *Group) matches(target string) bool {
	switch {
	case g.names != nil:
		return g.names[strings.ToLower(target)]
	case g.re != nil:
		return g.re.MatchString(target)
	}
	return true
}

// matchTarget is what a group's matcher is tested against for c.
func matchTarget(c Call) string {
	if c.Match != "" {
		return c.Match
	}
	var key string
	switch c.Event {
	case PreToolUse, PostToolUse, PostToolUseFailure, PermissionRequest, PermissionDenied:
		key = "tool_name"
	case SessionStart:
		key = "source"
	case SessionEnd:
		key = "reason"
	case PreCompact, PostCompact:
		key = "trigger"
	case Notification:
		key = "notification_type"
	case SubagentStart, SubagentStop:
		key = "agent_type"
	case FileChanged:
		key = "file_path"
	case ConfigChange:
		key = "source"
	}
	s, _ := c.Fields[key].(string)
	return s
}

var ifRe = regexp.MustCompile(`^\s*([A-Za-z0-9_\-]+)\s*(?:\((.*)\))?\s*$`)

// parseIf splits an if filter: "Bash(git *)" -> bash, "git *".
func parseIf(s string) (tool, pattern string, err error) {
	m := ifRe.FindStringSubmatch(s)
	if m == nil {
		return "", "", fmt.Errorf("if %q: use Tool or Tool(pattern)", s)
	}
	return strings.ToLower(m[1]), m[2], nil
}

// ifMatches applies a hook's if filter to a tool call, before anything is
// spawned. It only filters tool events; for the others it always passes.
func ifMatches(filter string, c Call) bool {
	name, _ := c.Fields["tool_name"].(string)
	if name == "" {
		return true
	}
	tool, pattern, err := parseIf(filter)
	if err != nil || tool != strings.ToLower(name) {
		return false
	}
	if pattern == "" {
		return true
	}
	in, _ := c.Fields["tool_input"].(map[string]any)
	return glob(pattern, primaryArg(in))
}

// primaryArg is the argument an if pattern is matched against: the shell
// command, else the path, URL or search pattern.
func primaryArg(in map[string]any) string {
	for _, k := range []string{"command", "file_path", "path", "url", "pattern", "query"} {
		if s, ok := in[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// glob matches s against p, where * is any run of characters (slashes
// included) and ? is one character.
func glob(p, s string) bool {
	var b strings.Builder
	b.WriteString("^")
	for _, r := range p {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile("(?s)" + b.String())
	return err == nil && re.MatchString(s)
}
