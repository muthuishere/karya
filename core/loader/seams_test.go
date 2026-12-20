package loader

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Rules: exactly one source per scope, in preference order; an empty or
// missing file falls through; a directory with the file's name is absent.
func TestRulesOneSourcePerScopeTable(t *testing.T) {
	type files map[string]string // relative to root ("R/") or home ("H/")
	cases := []struct {
		name  string
		files files
		want  []string // "scope:relpath"
	}{
		{"none", files{}, nil},
		{"project AGENTS only", files{"R/AGENTS.md": "a"}, []string{"project:R/AGENTS.md"}},
		{"project CLAUDE only", files{"R/CLAUDE.md": "c"}, []string{"project:R/CLAUDE.md"}},
		{"project both: AGENTS wins", files{"R/AGENTS.md": "a", "R/CLAUDE.md": "c"}, []string{"project:R/AGENTS.md"}},
		{"project AGENTS empty", files{"R/AGENTS.md": "\n\t ", "R/CLAUDE.md": "c"}, []string{"project:R/CLAUDE.md"}},
		{"user agents wins", files{"H/.agents/AGENTS.md": "u1", "H/.config/opencode/AGENTS.md": "u2", "H/.claude/CLAUDE.md": "u3"}, []string{"user:H/.agents/AGENTS.md"}},
		{"user opencode next", files{"H/.config/opencode/AGENTS.md": "u2", "H/.claude/CLAUDE.md": "u3"}, []string{"user:H/.config/opencode/AGENTS.md"}},
		{"user claude last", files{"H/.claude/CLAUDE.md": "u3"}, []string{"user:H/.claude/CLAUDE.md"}},
		{"user empty agents falls through", files{"H/.agents/AGENTS.md": "", "H/.claude/CLAUDE.md": "u3"}, []string{"user:H/.claude/CLAUDE.md"}},
		{"user then project", files{"H/.claude/CLAUDE.md": "u", "R/CLAUDE.md": "p"}, []string{"user:H/.claude/CLAUDE.md", "project:R/CLAUDE.md"}},
		{"same text in both scopes: once", files{"H/.agents/AGENTS.md": "same", "R/AGENTS.md": "same"}, []string{"user:H/.agents/AGENTS.md"}},
		{"project dup of user does not fall through", files{"H/.agents/AGENTS.md": "same", "R/AGENTS.md": "same", "R/CLAUDE.md": "other"}, []string{"user:H/.agents/AGENTS.md"}},
		{"other names ignored", files{"R/.claude/CLAUDE.md": "x", "R/GEMINI.md": "x", "R/docs/AGENTS.md": "x"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, home := t.TempDir(), t.TempDir()
			for rel, body := range c.files {
				base := root
				if strings.HasPrefix(rel, "H/") {
					base = home
				}
				write(t, filepath.Join(base, filepath.FromSlash(rel[2:])), body)
			}
			var got []string
			for _, r := range LoadRules(Paths{Root: root, Home: home}) {
				rel, base := r.Path, ""
				if strings.HasPrefix(rel, root) {
					rel, base = strings.TrimPrefix(rel, root), "R"
				} else {
					rel, base = strings.TrimPrefix(rel, home), "H"
				}
				got = append(got, string(r.Scope)+":"+base+filepath.ToSlash(rel))
			}
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

// A directory named AGENTS.md is not a rules file: the fallback serves.
func TestRulesDirectoryNamedLikeFile(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, "AGENTS.md"), 0o700)
	write(t, filepath.Join(root, "CLAUDE.md"), "c")
	rs := LoadRules(Paths{Root: root, Home: home})
	if len(rs) != 1 || filepath.Base(rs[0].Path) != "CLAUDE.md" {
		t.Fatalf("%+v", rs)
	}
}

// The cap never cuts a multi-byte character in half: the prompt must stay
// valid UTF-8 (providers reject or mangle it otherwise).
func TestRulesCapKeepsUTF8(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	write(t, filepath.Join(root, "AGENTS.md"), "x"+strings.Repeat("é", MaxRuleBytes))
	rs := LoadRules(Paths{Root: root, Home: home})
	if len(rs) != 1 {
		t.Fatal(rs)
	}
	if !utf8.ValidString(rs[0].Content) {
		t.Fatal("rules cut mid-rune: invalid UTF-8 in the prompt")
	}
	if !strings.Contains(rs[0].Content, "[truncated: AGENTS.md is") {
		t.Fatal("no marker")
	}
	// Exactly at the cap is not cut.
	write(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("a", MaxRuleBytes))
	if rs := LoadRules(Paths{Root: root, Home: home}); strings.Contains(rs[0].Content, "truncated") {
		t.Fatal("cut at the cap")
	}
}

func TestRulesSectionShape(t *testing.T) {
	if s := RulesSection(nil, nil); s.Body != "" || s.Render() != "" {
		t.Fatalf("empty rules render %q", s.Render())
	}
	if s := RulesSection(nil, &Backend{Prompt: "  \n"}); s.Body != "" {
		t.Fatal("blank backend prompt rendered")
	}
	s := RulesSection([]RuleSection{{Scope: ScopeProject, Path: `C:\w\AGENTS.md`, Content: "Use tabs.\n\n"}}, &Backend{Prompt: "be brief\n"})
	r := s.Render()
	for _, want := range []string{"# Project rules\n\n" + rulesLead, `<rules scope="project" path="C:/w/AGENTS.md">` + "\nUse tabs.\n</rules>", "<rules scope=\"" + string(ScopeBackend) + "\">\nbe brief\n</rules>"} {
		if !strings.Contains(r, want) && !(strings.Contains(want, `C:/w`) && filepath.Separator == '/') {
			t.Errorf("missing %q in\n%s", want, r)
		}
	}
	if strings.Index(r, "Use tabs.") > strings.Index(r, "be brief") {
		t.Fatal("backend prompt before the files")
	}
}

// The static prompt is deterministic: built twice from the same input it
// is byte-identical (it is the cache prefix every session shares), and it
// has no date, folder or session in it.
func TestSystemPromptDeterministic(t *testing.T) {
	rules := []RuleSection{{Scope: ScopeUser, Path: "/h/.agents/AGENTS.md", Content: "u"}, {Scope: ScopeProject, Path: "/r/AGENTS.md", Content: "p"}}
	a, b := SystemPrompt(rules, nil), SystemPrompt(rules, nil)
	if a != b {
		t.Fatal("not deterministic")
	}
	if strings.Contains(a, time.Now().Format("2006-01-02")) || strings.Contains(a, "# Environment") {
		t.Fatal("session data in the static prompt")
	}
	if !strings.HasPrefix(a, BehaviorPrompt) {
		t.Fatal("behaviour sections not first")
	}
	if strings.Index(a, "<rules scope=\"user\"") > strings.Index(a, "<rules scope=\"project\"") {
		t.Fatal("user rules must come before project rules")
	}
}

// Skills: one directory per scope; a directory without */SKILL.md counts
// as absent (stray files, an empty skill folder, a SKILL.md at the top, a
// SKILL.md that is a directory).
func TestSkillDirsTable(t *testing.T) {
	type tree []string // files to create, "R/" or "H/" prefixed; a trailing "/" makes a directory
	cases := []struct {
		name string
		tree tree
		want []string
	}{
		{"none", nil, nil},
		{"project agents", tree{"R/.agents/skills/a/SKILL.md"}, []string{"R/.agents/skills"}},
		{"project agents beats claude", tree{"R/.agents/skills/a/SKILL.md", "R/.claude/skills/b/SKILL.md"}, []string{"R/.agents/skills"}},
		{"project claude beats opencode", tree{"R/.claude/skills/b/SKILL.md", "R/.opencode/skills/c/SKILL.md"}, []string{"R/.claude/skills"}},
		{"project opencode last", tree{"R/.opencode/skills/c/SKILL.md"}, []string{"R/.opencode/skills"}},
		{"litter only falls through", tree{"R/.agents/skills/.DS_Store", "R/.agents/skills/README.md", "R/.claude/skills/b/SKILL.md"}, []string{"R/.claude/skills"}},
		{"empty skill folder falls through", tree{"R/.agents/skills/a/", "R/.claude/skills/b/SKILL.md"}, []string{"R/.claude/skills"}},
		{"top-level SKILL.md is not a skill", tree{"R/.agents/skills/SKILL.md", "R/.claude/skills/b/SKILL.md"}, []string{"R/.claude/skills"}},
		{"SKILL.md directory is not a skill", tree{"R/.agents/skills/a/SKILL.md/", "R/.claude/skills/b/SKILL.md"}, []string{"R/.claude/skills"}},
		{"nested deeper is not a skill", tree{"R/.agents/skills/a/b/SKILL.md", "R/.opencode/skills/c/SKILL.md"}, []string{"R/.opencode/skills"}},
		{"user agents", tree{"H/.agents/skills/a/SKILL.md", "H/.claude/skills/a/SKILL.md"}, []string{"H/.agents/skills"}},
		{"user opencode lives in .config", tree{"H/.config/opencode/skills/a/SKILL.md", "H/.opencode/skills/a/SKILL.md"}, []string{"H/.config/opencode/skills"}},
		{"project before user", tree{"H/.agents/skills/a/SKILL.md", "R/.claude/skills/a/SKILL.md"}, []string{"R/.claude/skills", "H/.agents/skills"}},
		{"skills is a file", tree{"R/.agents/skills", "R/.claude/skills/b/SKILL.md"}, []string{"R/.claude/skills"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, home := t.TempDir(), t.TempDir()
			base := func(rel string) string {
				if strings.HasPrefix(rel, "H/") {
					return filepath.Join(home, filepath.FromSlash(rel[2:]))
				}
				return filepath.Join(root, filepath.FromSlash(rel[2:]))
			}
			for _, f := range c.tree {
				if strings.HasSuffix(f, "/") {
					os.MkdirAll(base(f), 0o700)
				} else {
					write(t, base(f), "---\nname: x\ndescription: y\n---\n")
				}
			}
			var got []string
			for _, d := range SkillDirs(Paths{Root: root, Home: home}) {
				if rel, ok := strings.CutPrefix(d, root); ok {
					got = append(got, "R"+filepath.ToSlash(rel))
				} else {
					got = append(got, "H"+filepath.ToSlash(strings.TrimPrefix(d, home)))
				}
			}
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

// The environment section: everything a session pins, nothing that is
// the same for every session (that belongs in the static part).
func TestEnvironmentShape(t *testing.T) {
	t.Setenv("SHELL", "/bin/fakesh")
	dir := t.TempDir()
	now := time.Date(2030, 1, 2, 23, 59, 0, 0, time.UTC)
	got := Environment(dir, now)
	for _, want := range []string{"working directory: " + dir + "\n", "date: 2030-01-02", "shell: fakesh", "platform: "} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.HasSuffix(got, "\n") || strings.HasPrefix(got, "\n") {
		t.Fatal("not trimmed")
	}
	if Environment(dir, now) != got {
		t.Fatal("two compositions at the same instant differ")
	}
}

func TestShellName(t *testing.T) {
	t.Setenv("SHELL", "")
	t.Setenv("ComSpec", `C:\Windows\System32\cmd.exe`)
	if s := shellName(); s != "cmd" && filepath.Separator == '\\' {
		t.Fatalf("windows shell %q", s)
	}
	t.Setenv("ComSpec", "")
	if s := shellName(); s != "" {
		t.Fatalf("no shell: %q", s)
	}
	t.Setenv("SHELL", "/usr/local/bin/zsh")
	if s := shellName(); s != "zsh" {
		t.Fatalf("%q", s)
	}
}
