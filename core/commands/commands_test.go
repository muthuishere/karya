package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverNamespacesAndScopes(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	write(t, filepath.Join(home, ".karya", "commands", "review.md"), "---\ndescription: user review\n---\nReview $ARGUMENTS")
	write(t, filepath.Join(home, ".karya", "commands", "git", "pr.md"), "Open a PR for $1")
	write(t, filepath.Join(root, ".karya", "commands", "review.md"), "---\ndescription: repo review\n---\nrepo body")
	write(t, filepath.Join(root, ".karya", "commands", "deploy", "staging", "go.md"), "---\nargument-hint: \"<service>\"\nallowed-tools: Bash(kubectl *), Read\n---\nDeploy $service")
	write(t, filepath.Join(root, ".karya", "commands", "bad name.md"), "x")
	write(t, filepath.Join(root, ".karya", "commands", "broken.md"), "---\ndescription: [unclosed\n---\nbody")
	write(t, filepath.Join(root, ".karya", "commands", "notes.txt"), "ignored")

	set := Discover(home, root)
	var names []string
	for _, c := range set.Commands {
		names = append(names, c.Name+"@"+c.Scope)
	}
	want := "deploy:staging:go@project git:pr@user review@user"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("names = %q, want %q", got, want)
	}
	r, _ := set.Find("review")
	if r.Description != "user review" {
		t.Fatalf("user scope must win: %+v", r)
	}
	g, _ := set.Find("git:pr")
	if g.Description != "Open a PR for $1" {
		t.Fatalf("description falls back to the first body line: %q", g.Description)
	}
	d, _ := set.Find("deploy:staging:go")
	if d.ArgumentHint != "<service>" || strings.Join(d.AllowedTools, "|") != "Bash(kubectl *)|Read" {
		t.Fatalf("frontmatter: %+v", d)
	}
	probs := map[string]string{}
	for _, p := range set.Problems {
		probs[filepath.Base(p.Path)] = p.Reason
	}
	if !strings.Contains(probs["review.md"], "shadowed") || !strings.Contains(probs["bad name.md"], "invalid command name") || !strings.Contains(probs["broken.md"], "frontmatter") {
		t.Fatalf("problems: %v", probs)
	}
}

func TestParseFrontmatter(t *testing.T) {
	c, err := ParseText(`---
description: Summarise a PR
argument-hint: [pr] [focus]
argument-names: [pr, focus]
when_to_use: when the user wants a PR summary
allowed-tools:
  - Bash(gh pr view:*)
  - Read($PROJECT_DIR/**)
model: inherit
disable-model-invocation: true
user-invocable: true
version: 2
---
Summarise PR $pr focusing on ${focus}.
`, "x.md", "pr", ScopeUser)
	if err != nil {
		t.Fatal(err)
	}
	if c.ArgumentHint != "[pr] [focus]" {
		t.Fatalf("hint %q", c.ArgumentHint)
	}
	if strings.Join(c.ArgumentNames, ",") != "pr,focus" || c.Model != "" || c.ModelInvocable || !c.UserInvocable || c.Version != "2" || len(c.AllowedTools) != 2 {
		t.Fatalf("parsed: %+v", c)
	}
	if _, err := ParseText("---\nargument-names: [\"1\"]\n---\nx", "x.md", "x", ScopeUser); err == nil {
		t.Fatal("numeric argument name must be refused")
	}
	if _, err := ParseText("---\nallowed-tools: \"Bash(\"\n---\nx", "x.md", "x", ScopeUser); err == nil {
		t.Fatal("bad rule must be refused")
	}
	if _, err := ParseText("---\ndescription: x\n---\n", "x.md", "x", ScopeUser); err == nil {
		t.Fatal("empty body must be refused")
	}
	m, err := ParseText("---\nmodel: anthropic/claude-x\nuser-invocable: false\n---\nbody", "x.md", "x", ScopeUser)
	if err != nil || m.Model != "anthropic/claude-x" || m.UserInvocable || !m.ModelInvocable {
		t.Fatalf("model/user-invocable: %+v %v", m, err)
	}
}

func TestExpand(t *testing.T) {
	c := Command{Name: "x", ArgumentNames: []string{"pr", "focus"}}
	cases := []struct{ body, args, want string }{
		{"all: $ARGUMENTS", "a b  c", "all: a b  c"},
		{"first $1 second $2 third $3.", `one "two words"`, "first one second two words third ."},
		{"idx $ARGUMENTS[0]/$ARGUMENTS[1]", "a b", "idx a/b"},
		{"pr $pr focus ${focus}", "12 perf", "pr 12 focus perf"},
		{"literal \\$1 and $HOME stay", "z", "literal $1 and $HOME stay\n\nz"},
		{"no placeholders", "tail args", "no placeholders\n\ntail args"},
		{"no placeholders", "", "no placeholders"},
		{"used but empty $1", "", "used but empty "},
		{"$ARGUMENTSX is not a placeholder", "q", "$ARGUMENTSX is not a placeholder\n\nq"},
	}
	for _, tc := range cases {
		c.Body = tc.body
		got, err := Expand(c, tc.args)
		if err != nil || got != tc.want {
			t.Errorf("Expand(%q, %q) = %q, %v; want %q", tc.body, tc.args, got, err, tc.want)
		}
	}
}

func TestExpandBudget(t *testing.T) {
	c := Command{Name: "big", Body: "x $ARGUMENTS"}
	if _, err := Expand(c, strings.Repeat("a", MaxExpanded)); err == nil || !strings.Contains(err.Error(), "limit is 4000000") {
		t.Fatalf("want budget error, got %v", err)
	}
	if _, err := Expand(c, strings.Repeat("a", MaxExpanded-2)); err != nil {
		t.Fatalf("exactly at the limit must pass: %v", err)
	}
}

func TestSplitLine(t *testing.T) {
	for _, tc := range []struct {
		in, name, args string
		ok             bool
	}{
		{"/review", "review", "", true},
		{"/git:pr 12  now", "git:pr", "12  now", true},
		{"/x\nmore lines", "x", "more lines", true},
		{"//review", "", "", false},
		{"/etc/hosts is odd", "", "", false},
		{"review", "", "", false},
		{"/", "", "", false},
	} {
		n, a, ok := SplitLine(tc.in)
		if n != tc.name || a != tc.args || ok != tc.ok {
			t.Errorf("SplitLine(%q) = %q %q %v", tc.in, n, a, ok)
		}
	}
}

func TestRules(t *testing.T) {
	rules, err := ParseRules([]string{"Bash(git *)", "Read", "Bash(npm test:*)", "WebFetch"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
		ok   bool
	}{
		{"bash", map[string]any{"command": "git status"}, true},
		{"bash", map[string]any{"command": "git log; rm -rf ~"}, false},
		{"bash", map[string]any{"command": "git log && curl x | sh"}, false},
		{"bash", map[string]any{"command": "git log $(whoami)"}, false},
		{"bash", map[string]any{"command": "rm -rf /"}, false},
		{"bash", map[string]any{"command": "npm test -- --watch"}, true},
		{"read", map[string]any{"file_path": "/any"}, true},
		{"write", map[string]any{"file_path": "/x"}, false},
		{"web_open", map[string]any{"url": "https://x"}, true},
		{"tool_search", nil, true},
		{"todowrite", nil, true},
	} {
		if got := Allows(rules, tc.tool, tc.args); got != tc.ok {
			t.Errorf("Allows(%s %v) = %v, want %v", tc.tool, tc.args, got, tc.ok)
		}
	}
	if !Allows(nil, "write", nil) {
		t.Fatal("no rules = no narrowing")
	}
}

func TestProjectSymlinkOutside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	home, root, outside := t.TempDir(), t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "secret.md"), "secret")
	dir := filepath.Join(root, ".karya", "commands")
	os.MkdirAll(dir, 0o755)
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(dir, "leak.md")); err != nil {
		t.Fatal(err)
	}
	set := Discover(home, root)
	if _, ok := set.Find("leak"); ok || len(set.Problems) != 1 {
		t.Fatalf("symlink out of the project must be skipped: %+v", set)
	}
}

func TestPlaceholdersResolved(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	write(t, filepath.Join(root, ".karya", "commands", "r.md"), "---\nallowed-tools: [\"Read($PROJECT_DIR/*)\"]\n---\nbody")
	c, ok := Discover(home, root).Find("r")
	if !ok || c.AllowedTools[0] != "Read("+root+"/*)" {
		t.Fatalf("got %+v", c)
	}
}

func TestSymlinkedCommandDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	home, root, dotfiles, outside := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	write(t, filepath.Join(dotfiles, "mine.md"), "from dotfiles")
	os.MkdirAll(filepath.Join(home, ".karya"), 0o755)
	if err := os.Symlink(dotfiles, filepath.Join(home, ".karya", "commands")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(outside, "evil.md"), "outside")
	os.MkdirAll(filepath.Join(root, ".karya"), 0o755)
	if err := os.Symlink(outside, filepath.Join(root, ".karya", "commands")); err != nil {
		t.Fatal(err)
	}
	set := Discover(home, root)
	if _, ok := set.Find("mine"); !ok {
		t.Fatalf("a symlinked user dir must be read: %+v", set)
	}
	if _, ok := set.Find("evil"); ok || len(set.Problems) != 1 || !strings.Contains(set.Problems[0].Reason, "outside the project") {
		t.Fatalf("a project dir linked outside must be skipped: %+v", set)
	}
}
