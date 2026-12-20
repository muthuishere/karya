package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// Edge cases for expansion, argument splitting, discovery precedence and
// allowed-tools rules.

func TestSplitArgsTable(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{"a b", []string{"a", "b"}},
		{"a\tb\nc\r\nd", []string{"a", "b", "c", "d"}},
		{`"a b" c`, []string{"a b", "c"}},
		{`'a "b"' c`, []string{`a "b"`, "c"}},
		{`"it's" x`, []string{"it's", "x"}},
		{`""`, []string{""}}, // an explicit empty argument
		{`'' x`, []string{"", "x"}},
		{`a\ b`, []string{"a b"}},
		{`'a\ b'`, []string{`a\ b`}}, // no escapes in single quotes
		{`"a\"b"`, []string{`a"b`}},
		{`trailing\`, []string{`trailing\`}},
		{`"unterminated x`, []string{"unterminated x"}},
		{`ab"cd"ef`, []string{"abcdef"}},
		{"héllo wörld 日本", []string{"héllo", "wörld", "日本"}},
		{"emoji 👍🏽 ok", []string{"emoji", "👍🏽", "ok"}},
	}
	for _, tc := range tests {
		got := SplitArgs(tc.in)
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") || len(got) != len(tc.want) {
			t.Errorf("SplitArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExpandEdges(t *testing.T) {
	named := []string{"who", "what"}
	tests := []struct {
		name, body, args string
		names            []string
		want             string
	}{
		{"unicode args", "hi $1 and $2", "José 日本語", nil, "hi José and 日本語"},
		{"quoted arg", "[$1]", `"two words" rest`, nil, "[two words]"},
		{"args trimmed", "[$ARGUMENTS]", "  padded  ", nil, "[padded]"},
		{"whitespace-only args not appended", "body", "   \n ", nil, "body"},
		{"append keeps newlines", "body", "line1\nline2", nil, "body\n\nline1\nline2"},
		{"missing index empty", "[$ARGUMENTS[5]]", "a", nil, "[]"},
		{"$0 is used and empty", "[$0]", "a", nil, "[]"},
		{"$10 is the tenth", "$10", "1 2 3 4 5 6 7 8 9 ten", nil, "ten"},
		{"named", "$who does $what", "ana runs", named, "ana does runs"},
		{"braced named", "${who}!", "ana", named, "ana!"},
		{"unknown braced stays", "${HOME} $who", "ana", named, "${HOME} ana"},
		{"named missing empty", "[$what]", "ana", named, "[]"},
		{"name prefix not substituted", "$whom", "ana", named, "$whom\n\nana"},
		{"escape then name", `\$who $who`, "ana", named, "$who ana"},
		{"escaped ARGUMENTS appends", `\$ARGUMENTS`, "x", nil, "$ARGUMENTS\n\nx"},
		{"$ in args is not re-expanded", "$1", "$2", nil, "$2"},
		{"args with $ARGUMENTS literal", "<$ARGUMENTS>", "$ARGUMENTS", nil, "<$ARGUMENTS>"},
		{"ARGUMENTS_x is not it", "$ARGUMENTS_x", "q", nil, "$ARGUMENTS_x\n\nq"},
		{"ARGUMENTS then bracket text", "$ARGUMENTS[x]", "q", nil, "q[x]"},
		{"dollar alone", "costs $ and $$", "", nil, "costs $ and $$"},
		{"shell var kept", "echo $PATH", "", nil, "echo $PATH"},
	}
	for _, tc := range tests {
		c := Command{Name: "x", Body: tc.body, ArgumentNames: tc.names}
		got, err := Expand(c, tc.args)
		if err != nil || got != tc.want {
			t.Errorf("%s: Expand(%q, %q) = %q, %v; want %q", tc.name, tc.body, tc.args, got, err, tc.want)
		}
	}
}

func TestExpandBudgetCountsCharactersNotBytes(t *testing.T) {
	c := Command{Name: "u", Body: "$ARGUMENTS"}
	arg := strings.Repeat("é", MaxExpanded) // 2 bytes each: 8M bytes, 4M characters
	out, err := Expand(c, arg)
	if err != nil || utf8.RuneCountInString(out) != MaxExpanded {
		t.Fatalf("4M characters must pass: %v", err)
	}
	if _, err := Expand(c, arg+"é"); err == nil {
		t.Fatal("4M+1 characters passed")
	}
	// The append path counts the separator.
	c.Body = "b"
	if _, err := Expand(c, strings.Repeat("a", MaxExpanded-3)); err != nil {
		t.Fatalf("append at the limit: %v", err)
	}
	if _, err := Expand(c, strings.Repeat("a", MaxExpanded-2)); err == nil {
		t.Fatal("append over the limit passed")
	}
}

func TestSplitLineEdges(t *testing.T) {
	tests := []struct {
		in, name, args string
		ok             bool
	}{
		{"/a\targs", "a", "args", true},
		{"/a\r\nx", "a", "x", true},
		{"/a   ", "a", "", true},
		{"/git:pr:sub x", "git:pr:sub", "x", true},
		{"/git::pr", "", "", false},
		{"/:x", "", "", false},
		{"/x:", "", "", false},
		{"/.hidden", "", "", false},
		{"/-flag", "", "", false},
		{"/ünïcode", "", "", false},
		{" /lead", "", "", false},
		{"/a.b-c_d", "a.b-c_d", "", true},
		{"///x", "", "", false},
		{"/C:\\path", "", "", false},
	}
	for _, tc := range tests {
		n, a, ok := SplitLine(tc.in)
		if n != tc.name || a != tc.args || ok != tc.ok {
			t.Errorf("SplitLine(%q) = %q %q %v", tc.in, n, a, ok)
		}
	}
}

func TestDiscoverPrecedenceUserBeatsProject(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	write(t, filepath.Join(home, ".karya", "commands", "review.md"), "user review")
	write(t, filepath.Join(root, ".karya", "commands", "review.md"), "---\nallowed-tools: Bash\n---\nproject review")
	write(t, filepath.Join(root, ".karya", "commands", "only.md"), "project only")
	set := Discover(home, root)
	c, ok := set.Find("review")
	if !ok || c.Scope != ScopeUser || c.Body != "user review" || len(c.AllowedTools) != 0 {
		t.Fatalf("user must win: %+v", c)
	}
	if len(set.Problems) != 1 || !strings.Contains(set.Problems[0].Reason, "shadowed") {
		t.Fatalf("shadow not reported: %+v", set.Problems)
	}
	if c, ok := set.Find("only"); !ok || c.Scope != ScopeProject {
		t.Fatalf("project-only command missing: %+v", c)
	}
	// Sorted by name.
	for i := 1; i < len(set.Commands); i++ {
		if set.Commands[i-1].Name > set.Commands[i].Name {
			t.Fatalf("not sorted: %v", set.Commands)
		}
	}
}

func TestDiscoverHomeIsRoot(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".karya", "commands", "a.md"), "a")
	set := Discover(home, home)
	if len(set.Commands) != 1 || len(set.Problems) != 0 || set.Commands[0].Scope != ScopeUser {
		t.Fatalf("home as folder: %+v", set)
	}
}

func TestDiscoverSkipsBadFiles(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(root, ".karya", "commands")
	write(t, filepath.Join(dir, "ok.md"), "fine")
	write(t, filepath.Join(dir, "UPPER.MD"), "upper ext")
	write(t, filepath.Join(dir, "notes.txt"), "not a command")
	write(t, filepath.Join(dir, "bad name.md"), "space in name")
	write(t, filepath.Join(dir, "empty.md"), "---\ndescription: x\n---\n   \n")
	write(t, filepath.Join(dir, "unclosed.md"), "---\ndescription: x\nbody")
	write(t, filepath.Join(dir, "badrule.md"), "---\nallowed-tools: [\"Bash(git *\"]\n---\nbody")
	write(t, filepath.Join(dir, "badyaml.md"), "---\ndescription: [unclosed\n---\nbody")
	write(t, filepath.Join(dir, "badname.md"), "---\nargument-names: [\"1\"]\n---\nbody")
	write(t, filepath.Join(dir, "sub", "deep.md"), "deep")
	set := Discover(home, root)
	names := map[string]bool{}
	for _, c := range set.Commands {
		names[c.Name] = true
	}
	if !names["ok"] || !names["UPPER"] || !names["sub:deep"] || len(names) != 3 {
		t.Fatalf("commands = %v", names)
	}
	if len(set.Problems) != 6 {
		t.Fatalf("problems = %+v", set.Problems)
	}
}

func TestDiscoverTooLarge(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	write(t, filepath.Join(root, ".karya", "commands", "big.md"), strings.Repeat("x", maxFile+1))
	set := Discover(home, root)
	if len(set.Commands) != 0 || len(set.Problems) != 1 || !strings.Contains(set.Problems[0].Reason, "too large") {
		t.Fatalf("%+v", set.Problems)
	}
}

func TestParseTextEdges(t *testing.T) {
	tests := []struct {
		name, text string
		check      func(Command, error) bool
	}{
		{"bom and crlf", "\ufeff---\r\ndescription: d\r\n---\r\nbody\r\n", func(c Command, err error) bool {
			return err == nil && c.Description == "d" && c.Body == "body"
		}},
		{"hint unquoted brackets", "---\nargument-hint: [pr] [focus]\n---\nb", func(c Command, err error) bool {
			return err == nil && c.ArgumentHint == "[pr] [focus]"
		}},
		{"hint as list", "---\nargument-hint: [a, b]\n---\nb", func(c Command, err error) bool {
			return err == nil && c.ArgumentHint != ""
		}},
		{"tools comma string with parens", "---\nallowed-tools: Bash(git add, git commit), Read\n---\nb", func(c Command, err error) bool {
			return err == nil && len(c.AllowedTools) == 2 && c.AllowedTools[0] == "Bash(git add, git commit)"
		}},
		{"tools space string", "---\nallowed-tools: Read Grep Bash(git *)\n---\nb", func(c Command, err error) bool {
			return err == nil && len(c.AllowedTools) == 3 && c.AllowedTools[2] == "Bash(git *)"
		}},
		{"tools map rejected", "---\nallowed-tools: {a: 1}\n---\nb", func(c Command, err error) bool { return err != nil }},
		{"model inherit any case", "---\nmodel: Inherit\n---\nb", func(c Command, err error) bool { return err == nil && c.Model == "" }},
		{"disable-model-invocation", "---\ndisable-model-invocation: true\n---\nb", func(c Command, err error) bool {
			return err == nil && !c.ModelInvocable && c.UserInvocable
		}},
		{"disable false", "---\ndisable-model-invocation: false\n---\nb", func(c Command, err error) bool { return err == nil && c.ModelInvocable }},
		{"argument name ARGUMENTS rejected", "---\nargument-names: [ARGUMENTS]\n---\nb", func(c Command, err error) bool { return err != nil }},
		{"description from heading", "# Title here\n\nrest", func(c Command, err error) bool { return err == nil && c.Description == "Title here" }},
		{"long description clipped", strings.Repeat("w", 300), func(c Command, err error) bool {
			return err == nil && utf8.RuneCountInString(c.Description) == 100
		}},
		{"three dashes in body only", "body\n---\nmore", func(c Command, err error) bool { return err == nil && strings.Contains(c.Body, "---") }},
		{"empty frontmatter", "---\n---\nbody", func(c Command, err error) bool { return err == nil && c.Body == "body" }},
		{"when-to-use dash form", "---\nwhen-to-use: always\n---\nb", func(c Command, err error) bool { return err == nil && c.WhenToUse == "always" }},
		{"version number", "---\nversion: 1.2\n---\nb", func(c Command, err error) bool { return err == nil && c.Version == "1.2" }},
	}
	for _, tc := range tests {
		c, err := ParseText(tc.text, "p.md", "p", ScopeUser)
		if !tc.check(c, err) {
			t.Errorf("%s: %+v %v", tc.name, c, err)
		}
	}
}

func TestAllowsTable(t *testing.T) {
	r := func(e ...string) []Rule {
		rules, err := ParseRules(e)
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}
	tests := []struct {
		name  string
		rules []Rule
		tool  string
		args  map[string]any
		want  bool
	}{
		{"case-insensitive tool", r("READ"), "Read", nil, true},
		{"star tool", r("*"), "anything", nil, true},
		{"mcp glob", r("mcp__gh__*"), "mcp__gh__issue", nil, true},
		{"mcp glob other server", r("mcp__gh__*"), "mcp__slack__post", nil, false},
		{"pattern star any args", r("Bash(*)"), "bash", map[string]any{"command": "rm -rf /"}, true},
		{"bash no command arg", r("Bash(git *)"), "bash", map[string]any{}, false},
		{"bash non-string command", r("Bash(git *)"), "bash", map[string]any{"command": 5}, false},
		{"bash leading space trimmed", r("Bash(git *)"), "bash", map[string]any{"command": "  git log"}, true},
		{"bash backtick", r("Bash(git *)"), "bash", map[string]any{"command": "git log `rm x`"}, false},
		{"bash redirect", r("Bash(git *)"), "bash", map[string]any{"command": "git log > /etc/x"}, false},
		{"bash newline", r("Bash(git *)"), "bash", map[string]any{"command": "git log\nrm -rf ~"}, false},
		{"bash chained pattern allows chains", r("Bash(make && *)"), "bash", map[string]any{"command": "make && make test"}, true},
		{"bash prefix form", r("Bash(npm run:*)"), "bash", map[string]any{"command": "npm run build"}, true},
		{"bash prefix form chained", r("Bash(npm run:*)"), "bash", map[string]any{"command": "npm run x; rm -rf ~"}, false},
		{"bash file_path ignored", r("Bash(git *)"), "bash", map[string]any{"file_path": "git x"}, false},
		{"read path", r("Read(src/*)"), "read", map[string]any{"path": "src/a.go"}, true},
		{"read path outside", r("Read(src/*)"), "read", map[string]any{"path": "lib/a.go"}, false},
		{"read dot-dot escape", r("Read(src/*)"), "read", map[string]any{"path": "src/../../etc/passwd"}, false},
		{"read dot-slash cleaned", r("Read(src/*)"), "read", map[string]any{"path": "./src/a.go"}, true},
		{"read abs dot-dot", r("Read(/proj/*)"), "read", map[string]any{"path": "/proj/../etc/passwd"}, false},
		{"read decoy file_path", r("Read(src/*)"), "read", map[string]any{"file_path": "src/ok", "path": "/etc/passwd"}, false},
		{"read decoy command", r("Read(src/*)"), "read", map[string]any{"command": "src/ok", "path": "/etc/passwd"}, false},
		{"grep path not pattern", r("Grep(src/*)"), "grep", map[string]any{"pattern": "TODO", "path": "src/x"}, true},
		{"grep no path uses pattern", r("Grep(TODO*)"), "grep", map[string]any{"pattern": "TODO later"}, true},
		{"webfetch alias", r("WebFetch"), "web_fetch", map[string]any{"url": "https://x"}, true},
		{"webfetch alias pattern", r("WebFetch(https://docs.example.com/*)"), "web_fetch", map[string]any{"url": "https://docs.example.com/a"}, true},
		{"webfetch alias other host", r("WebFetch(https://docs.example.com/*)"), "web_fetch", map[string]any{"url": "https://evil.example.com/a"}, false},
		{"web_fetch rule old tool name", r("web_fetch"), "web_open", map[string]any{"url": "https://x"}, true},
		{"websearch alias", r("WebSearch"), "web_search", map[string]any{"query": "q"}, true},
		{"multiedit alias", r("MultiEdit"), "edit", map[string]any{"path": "x"}, true},
		{"always allowed skill", r("Read"), "skill", nil, true},
		{"always allowed skill_search", r("Read"), "skill_search", nil, true},
		{"slash_command not always allowed", r("Read"), "slash_command", nil, false},
		{"task not always allowed", r("Read"), "task", map[string]any{"prompt": "x"}, false},
		{"glob ? one char", r("Read(a?.go)"), "read", map[string]any{"path": "ab.go"}, true},
		{"regex metachar literal", r("Read(a.go)"), "read", map[string]any{"path": "abgo"}, false},
		{"unicode path", r("Read(données/*)"), "read", map[string]any{"path": "données/é.md"}, true},
		{"second rule matches", r("Bash(git *)", "Bash(ls *)"), "bash", map[string]any{"command": "ls -la"}, true},
	}
	for _, tc := range tests {
		if got := Allows(tc.rules, tc.tool, tc.args); got != tc.want {
			t.Errorf("%s: Allows(%v, %s, %v) = %v, want %v", tc.name, tc.rules, tc.tool, tc.args, got, tc.want)
		}
	}
}

func TestAllowsWindowsPaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		// Backslashes are ordinary characters off Windows; the pure check
		// below is that slash forms still match.
		rules, _ := ParseRules([]string{"Read(C:/proj/*)"})
		if !Allows(rules, "read", map[string]any{"path": "C:/proj/a.go"}) {
			t.Fatal("slash form of a drive path did not match")
		}
		return
	}
	rules, _ := ParseRules([]string{`Read(C:\proj\*)`})
	if !Allows(rules, "read", map[string]any{"path": `C:\proj\a.go`}) || Allows(rules, "read", map[string]any{"path": `C:\proj\..\x`}) {
		t.Fatal("windows path rules")
	}
}

func TestParseRulesTable(t *testing.T) {
	tests := []struct {
		in   string
		want Rule
		ok   bool
	}{
		{"Bash", Rule{Tool: "bash"}, true},
		{" Bash(git *) ", Rule{Tool: "bash", Pattern: "git *"}, true},
		{"Bash( git * )", Rule{Tool: "bash", Pattern: "git *"}, true},
		{"mcp__a__b", Rule{Tool: "mcp__a__b"}, true},
		{"git:pr", Rule{Tool: "git:pr"}, true},
		{"Bash(", Rule{}, false},
		{"(x)", Rule{}, false},
		{"Bash (x)", Rule{}, false},
		{"", Rule{}, false},
	}
	for _, tc := range tests {
		got, err := ParseRules([]string{tc.in})
		if (err == nil) != tc.ok || (tc.ok && got[0] != tc.want) {
			t.Errorf("ParseRules(%q) = %+v, %v", tc.in, got, err)
		}
	}
}

func TestResolvePlaceholders(t *testing.T) {
	tests := map[string]string{
		"Read($PROJECT_DIR/*)":   "Read(/p/*)",
		"Read(${PROJECT_DIR}/*)": "Read(/p/*)",
		"Read($HOME/.cfg)":       "Read(/h/.cfg)",
		"Read(${HOME}/x)":        "Read(/h/x)",
		"Read($PROJECT_DIRX)":    "Read(/pX)", // prefix replace: documented as is
		"Bash(echo $OTHER)":      "Bash(echo $OTHER)",
	}
	for in, want := range tests {
		if got := ResolvePlaceholders(in, "/p", "/h"); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{"a": true, "a:b": true, "a1.b-c_d": true, "": false, "a:": false,
		":a": false, "a b": false, "_a": false, "a/b": false, "é": false} {
		if ValidName(name) != want {
			t.Errorf("ValidName(%q) != %v", name, want)
		}
	}
}

func TestDiscoverUnreadableDir(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("permission bits")
	}
	home, root := t.TempDir(), t.TempDir()
	sub := filepath.Join(root, ".karya", "commands", "locked")
	write(t, filepath.Join(sub, "x.md"), "x")
	write(t, filepath.Join(root, ".karya", "commands", "ok.md"), "ok")
	os.Chmod(sub, 0o000)
	defer os.Chmod(sub, 0o755)
	set := Discover(home, root)
	if _, ok := set.Find("ok"); !ok || len(set.Problems) != 1 {
		t.Fatalf("%+v", set)
	}
}
