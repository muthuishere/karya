// Package commands discovers user-defined slash commands (markdown prompt
// files) and expands them into prompts.
//
// Locations: ~/.karya/commands/**.md (scope "user") and
// <folder>/.karya/commands/**.md (scope "project"). The name is the path
// below the commands dir without ".md", with "/" turned into ":"
// (git/pr.md -> "git:pr").
//
// This package is stdlib + yaml only: it never links the engine, so the
// server, karya -p and tests can all use it.
package commands

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/muthuishere/karya/core/extensions"
)

// Scopes.
const (
	ScopeUser    = "user"
	ScopeProject = "project"
)

// TypePrompt is the only type a command file can have: it expands to a
// prompt for the model. Local commands are the clients' builtins.
const TypePrompt = "prompt"

// MaxExpanded is the largest expanded prompt, in characters.
const MaxExpanded = 4_000_000

// maxFile is the largest command file read; anything bigger cannot expand
// under MaxExpanded anyway.
const maxFile = 4 << 20

// Command is one user-defined command.
type Command struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"` // always "prompt"
	Scope         string   `json:"scope"`
	Description   string   `json:"description"`
	ArgumentHint  string   `json:"argument_hint,omitempty"`
	ArgumentNames []string `json:"argument_names,omitempty"`
	WhenToUse     string   `json:"when_to_use,omitempty"`
	AllowedTools  []string `json:"allowed_tools,omitempty"` // narrowing rules, placeholders resolved
	Model         string   `json:"model,omitempty"`         // "" = inherit
	Effort        string   `json:"effort,omitempty"`
	Version       string   `json:"version,omitempty"`
	// ModelInvocable is false when disable-model-invocation is set: only the
	// user can run it.
	ModelInvocable bool `json:"model_invocable"`
	// UserInvocable is false for model-only commands (hidden from menus).
	UserInvocable bool   `json:"user_invocable"`
	Path          string `json:"path"`
	Body          string `json:"-"`
}

// Problem is a command file that was skipped, or shadowed by another.
type Problem struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Set is the result of one discovery.
type Set struct {
	Commands []Command `json:"commands"`
	Problems []Problem `json:"problems,omitempty"`
}

// Find returns the command named name.
func (s Set) Find(name string) (Command, bool) {
	for _, c := range s.Commands {
		if c.Name == name {
			return c, true
		}
	}
	return Command{}, false
}

// Dirs are the command dirs: user first, then project.
func Dirs(home, root string) [2]string {
	return [2]string{filepath.Join(home, ".karya", "commands"), filepath.Join(root, ".karya", "commands")}
}

// Discover reads both command dirs. On a name in both scopes the user's
// own command wins: a cloned repo must not be able to replace a command the
// user wrote; the shadowed project file is reported as a problem.
func Discover(home, root string) Set {
	var set Set
	seen := map[string]int{}
	add := func(cmds []Command) {
		for _, c := range cmds {
			if j, ok := seen[c.Name]; ok {
				set.Problems = append(set.Problems, Problem{c.Path, fmt.Sprintf("/%s is shadowed by %s", c.Name, set.Commands[j].Path)})
				continue
			}
			for k, r := range c.AllowedTools {
				c.AllowedTools[k] = ResolvePlaceholders(r, root, home)
			}
			seen[c.Name] = len(set.Commands)
			set.Commands = append(set.Commands, c)
		}
	}
	for i, dir := range Dirs(home, root) {
		scope := ScopeUser
		if i == 1 {
			scope = ScopeProject
			if home != "" && filepath.Clean(dir) == filepath.Clean(Dirs(home, root)[0]) {
				break // the folder is the home dir: same files, read once
			}
		}
		cmds, probs := scan(dir, scope, root)
		set.Problems = append(set.Problems, probs...)
		add(cmds)
	}
	// Extensions come last: a user or project command of the same name wins.
	for _, x := range extensions.Active(home, root) {
		scope := ScopeUser
		if x.Scope == extensions.ScopeProject {
			scope = ScopeProject
		}
		cmds, probs := scan(filepath.Join(x.Dir, "commands"), scope, root)
		set.Problems = append(set.Problems, probs...)
		add(cmds)
	}
	sort.Slice(set.Commands, func(i, j int) bool { return set.Commands[i].Name < set.Commands[j].Name })
	return set
}

// segment is one namespace part of a command name.
var segment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidName reports whether name can be a command ("git:pr").
func ValidName(name string) bool {
	if name == "" {
		return false
	}
	for _, s := range strings.Split(name, ":") {
		if !segment.MatchString(s) {
			return false
		}
	}
	return true
}

// scan reads one commands dir. The dir may be a symlink (a dotfiles
// repo); a project's must still resolve inside the project.
func scan(dir, scope, root string) ([]Command, []Problem) {
	var cmds []Command
	var probs []Problem
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, nil // no such dir: nothing to read
	}
	if scope == ScopeProject {
		if realRoot, err := filepath.EvalSymlinks(root); err != nil || !within(realRoot, realDir) {
			return nil, []Problem{{dir, "resolves outside the project; skipped"}}
		}
	}
	dir = realDir
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p != dir {
				probs = append(probs, Problem{p, "unreadable: " + err.Error()})
			}
			return nil
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(p), ".md") {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		name := strings.ReplaceAll(filepath.ToSlash(strings.TrimSuffix(rel, filepath.Ext(rel))), "/", ":")
		if !ValidName(name) {
			probs = append(probs, Problem{p, fmt.Sprintf("invalid command name %q (letters, digits, _ . - per part)", name)})
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 && scope == ScopeProject {
			// A repo's command must not read files outside the repo.
			t, err := filepath.EvalSymlinks(p)
			if err != nil || !within(realDir, t) {
				probs = append(probs, Problem{p, "symlink points outside .karya/commands"})
				return nil
			}
		}
		c, err := Parse(p, name, scope)
		if err != nil {
			probs = append(probs, Problem{p, err.Error()})
			return nil
		}
		cmds = append(cmds, c)
		return nil
	})
	return cmds, probs
}

func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

var frontmatter = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n?---[ \t]*(?:\r?\n|$)(.*)$`)

// meta is the frontmatter. Lists may be YAML lists or one string.
type meta struct {
	Description            string    `yaml:"description"`
	ArgumentHint           yaml.Node `yaml:"argument-hint"`
	ArgumentNames          yaml.Node `yaml:"argument-names"`
	WhenToUse              string    `yaml:"when_to_use"`
	WhenToUseDash          string    `yaml:"when-to-use"`
	AllowedTools           yaml.Node `yaml:"allowed-tools"`
	Model                  string    `yaml:"model"`
	Effort                 string    `yaml:"effort"`
	Version                yaml.Node `yaml:"version"`
	DisableModelInvocation *bool     `yaml:"disable-model-invocation"`
	UserInvocable          *bool     `yaml:"user-invocable"`
}

// Parse reads one command file.
func Parse(path, name, scope string) (Command, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Command{}, fmt.Errorf("unreadable: %v", err)
	}
	if fi.Size() > maxFile {
		return Command{}, fmt.Errorf("too large (%d bytes; limit %d)", fi.Size(), maxFile)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Command{}, fmt.Errorf("unreadable: %v", err)
	}
	return ParseText(string(b), path, name, scope)
}

// ParseText parses a command file's content.
func ParseText(text, path, name, scope string) (Command, error) {
	text = strings.TrimPrefix(text, "\ufeff")
	c := Command{Name: name, Type: TypePrompt, Scope: scope, Path: path, ModelInvocable: true, UserInvocable: true}
	body := text
	var m meta
	if strings.HasPrefix(text, "---") {
		fm := frontmatter.FindStringSubmatch(text)
		if fm == nil {
			return Command{}, errors.New("frontmatter: no closing ---")
		}
		if err := yaml.Unmarshal([]byte(quoteHint(fm[1])), &m); err != nil {
			return Command{}, fmt.Errorf("frontmatter: %v", err)
		}
		body = fm[2]
	}
	c.Body = strings.TrimSpace(body)
	c.Description = oneLine(m.Description)
	if c.Description == "" {
		c.Description = firstLine(c.Body)
	}
	var err error
	if c.ArgumentHint, err = scalarOrJoin(m.ArgumentHint, " "); err != nil {
		return Command{}, fmt.Errorf("argument-hint: %v", err)
	}
	if c.ArgumentNames, err = list(m.ArgumentNames, false); err != nil {
		return Command{}, fmt.Errorf("argument-names: %v", err)
	}
	for _, n := range c.ArgumentNames {
		if !argName.MatchString(n) || isNumeric(n) || n == "ARGUMENTS" {
			return Command{}, fmt.Errorf("argument-names: %q is not a usable name (letters, digits, _; not a number, not ARGUMENTS)", n)
		}
	}
	if c.AllowedTools, err = list(m.AllowedTools, true); err != nil {
		return Command{}, fmt.Errorf("allowed-tools: %v", err)
	}
	if _, err := ParseRules(c.AllowedTools); err != nil {
		return Command{}, fmt.Errorf("allowed-tools: %v", err)
	}
	c.WhenToUse = oneLine(m.WhenToUse)
	if c.WhenToUse == "" {
		c.WhenToUse = oneLine(m.WhenToUseDash)
	}
	c.Model = strings.TrimSpace(m.Model)
	if strings.EqualFold(c.Model, "inherit") {
		c.Model = ""
	}
	c.Effort = strings.TrimSpace(m.Effort)
	c.Version, _ = scalarOrJoin(m.Version, " ")
	if m.DisableModelInvocation != nil && *m.DisableModelInvocation {
		c.ModelInvocable = false
	}
	if m.UserInvocable != nil && !*m.UserInvocable {
		c.UserInvocable = false
	}
	if c.Body == "" {
		return Command{}, errors.New("empty body")
	}
	return c, nil
}

// hintLine is a one-line argument-hint that is not quoted.
var hintLine = regexp.MustCompile(`(?m)^argument-hint:[ \t]*([^"'\s].*?)[ \t]*\r?$`)

// quoteHint quotes an argument-hint value: "[pr] [focus]" is the usual way
// to write one, and it is not valid YAML unquoted. The hint is shown as
// written.
func quoteHint(fm string) string {
	return hintLine.ReplaceAllStringFunc(fm, func(l string) string {
		v := hintLine.FindStringSubmatch(l)[1]
		return "argument-hint: " + strconv.Quote(v)
	})
}

var argName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func isNumeric(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func firstLine(body string) string {
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#"))
		if l != "" {
			if r := []rune(l); len(r) > 100 {
				l = string(r[:99]) + "…"
			}
			return l
		}
	}
	return ""
}

// scalarOrJoin reads a scalar, or a list joined with sep.
func scalarOrJoin(n yaml.Node, sep string) (string, error) {
	switch n.Kind {
	case 0:
		return "", nil
	case yaml.ScalarNode:
		return strings.TrimSpace(n.Value), nil
	case yaml.SequenceNode:
		var parts []string
		for _, e := range n.Content {
			if e.Kind != yaml.ScalarNode {
				return "", errors.New("must be a string or a list of strings")
			}
			parts = append(parts, e.Value)
		}
		return strings.Join(parts, sep), nil
	}
	return "", errors.New("must be a string or a list of strings")
}

// list reads a YAML list, or one string split on commas (rules: commas
// outside parentheses) and, with no comma, on spaces outside parentheses.
func list(n yaml.Node, rules bool) ([]string, error) {
	switch n.Kind {
	case 0:
		return nil, nil
	case yaml.SequenceNode:
		var out []string
		for _, e := range n.Content {
			if e.Kind != yaml.ScalarNode {
				return nil, errors.New("must be a string or a list of strings")
			}
			if v := strings.TrimSpace(e.Value); v != "" {
				out = append(out, v)
			}
		}
		return out, nil
	case yaml.ScalarNode:
		return splitOutsideParens(n.Value), nil
	}
	return nil, errors.New("must be a string or a list of strings")
}

func splitOutsideParens(s string) []string {
	sep := func(r rune) bool { return r == ',' }
	if !strings.Contains(stripParens(s), ",") {
		sep = func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' }
	}
	var out []string
	depth, start := 0, 0
	flush := func(end int) {
		if v := strings.TrimSpace(s[start:end]); v != "" {
			out = append(out, v)
		}
	}
	for i, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')' && depth > 0:
			depth--
		case depth == 0 && sep(r):
			flush(i)
			start = i + utf8.RuneLen(r)
		}
	}
	flush(len(s))
	return out
}

// stripParens drops parenthesised parts ("Bash(a, b), Read" -> "Bash, Read").
func stripParens(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')' && depth > 0:
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SplitLine splits "/name args" into the command name and the argument
// text. ok is false when line is not a command call: no leading "/", the
// "//" escape, or a first word that is not a valid name ("/etc/hosts").
func SplitLine(line string) (name, args string, ok bool) {
	if !strings.HasPrefix(line, "/") || strings.HasPrefix(line, "//") {
		return "", "", false
	}
	rest := line[1:]
	i := strings.IndexFunc(rest, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' })
	if i < 0 {
		name = rest
	} else {
		name, args = rest[:i], strings.TrimSpace(rest[i:])
	}
	if !ValidName(name) {
		return "", "", false
	}
	return name, args, true
}

// ResolvePlaceholders resolves $PROJECT_DIR and $HOME (also ${...}) in a
// rule, so a command can name paths without hard-coding them.
func ResolvePlaceholders(s, root, home string) string {
	r := strings.NewReplacer("${PROJECT_DIR}", root, "$PROJECT_DIR", root, "${HOME}", home, "$HOME", home)
	return r.Replace(s)
}
