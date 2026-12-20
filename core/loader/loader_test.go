package loader

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func paths(t *testing.T) Paths {
	return Paths{Root: t.TempDir(), Home: t.TempDir()}
}

func TestRulesOrderAndMissing(t *testing.T) {
	p := paths(t)
	write(t, filepath.Join(p.Root, "AGENTS.md"), "project agents")
	write(t, filepath.Join(p.Home, ".claude", "CLAUDE.md"), "user claude") // user fallback: no .agents/AGENTS.md
	write(t, filepath.Join(p.Root, "CLAUDE.md"), "project claude")         // never read: AGENTS.md exists
	write(t, filepath.Join(p.Home, ".agents", "AGENTS.md"), "  \n")        // empty: falls through
	write(t, filepath.Join(p.Root, ".claude", "CLAUDE.md"), "not in plan") // never read
	rules := LoadRules(p)
	var got []string
	for _, r := range rules {
		got = append(got, r.Content)
	}
	want := []string{"user claude", "project agents"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	sp := SystemPrompt(rules, &Backend{Prompt: "backend says"})
	iu, ia, ib := strings.Index(sp, "user claude"), strings.Index(sp, "project agents"), strings.Index(sp, "backend says")
	if !strings.HasPrefix(sp, BehaviorPrompt) || !(iu < ia && ia < ib) {
		t.Fatalf("bad order:\n%s", sp)
	}
}

func TestSkillDirsOnePerScopeAgentsFirst(t *testing.T) {
	p := paths(t)
	skill := func(dir, name, desc string) {
		write(t, filepath.Join(dir, name, "SKILL.md"), "---\nname: "+name+"\ndescription: "+desc+"\n---\nbody")
	}
	skill(filepath.Join(p.Home, ".claude", "skills"), "dup", "user")
	skill(filepath.Join(p.Root, ".opencode", "skills"), "dup", "project-opencode") // never used: .agents wins
	skill(filepath.Join(p.Root, ".agents", "skills"), "dup", "project-agents")
	skill(filepath.Join(p.Root, ".claude", "skills"), "dup", "project-claude") // never used: .agents wins
	skill(filepath.Join(p.Home, ".config", "opencode", "skills"), "only-user", "u")
	dirs := SkillDirs(p)
	if len(dirs) != 2 || !strings.HasPrefix(dirs[0], p.Root) || !strings.Contains(dirs[0], ".agents") || !strings.Contains(dirs[1], ".claude") {
		t.Fatalf("dirs %v", dirs) // project .agents, user .claude (no ~/.agents/skills)
	}
	rep := MeasureSkills(dirs)
	// user .config/opencode is never read: user scope chose .claude/skills.
	// toolnexus keeps the first "dup" (project-agents) and skips the user copy.
	if rep.Loaded != 1 || !strings.Contains(rep.Catalog, "**dup**: project-agents") || strings.Contains(rep.Catalog, "only-user") {
		t.Fatalf("loaded %d catalog %s", rep.Loaded, rep.Catalog)
	}
}

func TestSkillDirsUserFallbackWhenAgentsAndClaudeAbsent(t *testing.T) {
	p := paths(t)
	skill := func(dir, name, desc string) {
		write(t, filepath.Join(dir, name, "SKILL.md"), "---\nname: "+name+"\ndescription: "+desc+"\n---\nbody")
	}
	skill(filepath.Join(p.Home, ".config", "opencode", "skills"), "only-user", "u")
	dirs := SkillDirs(p)
	if len(dirs) != 1 || !strings.Contains(dirs[0], "opencode") {
		t.Fatalf("dirs %v", dirs)
	}
}

func TestSkillDirsEmptyPreferredFallsThrough(t *testing.T) {
	p := paths(t)
	if err := os.MkdirAll(filepath.Join(p.Root, ".agents", "skills"), 0o755); err != nil { // exists but no skills: absent
		t.Fatal(err)
	}
	write(t, filepath.Join(p.Root, ".agents", "skills", ".DS_Store"), "junk") // litter is not a skill
	write(t, filepath.Join(p.Root, ".claude", "skills", "a", "SKILL.md"), "---\nname: a\ndescription: d\n---\nbody")
	dirs := SkillDirs(p)
	if len(dirs) != 1 || !strings.Contains(dirs[0], ".claude") {
		t.Fatalf(".agents/skills without any SKILL.md must fall through to .claude/skills, got %v", dirs)
	}
}

func TestMCPMergeAndNormalize(t *testing.T) {
	p := paths(t)
	write(t, filepath.Join(p.Home, ".claude.json"), `{"numStartups":3,"mcpServers":{
		"shared":{"command":"user-exe"},
		"spaced":{"command":"/Applications/My Tool/bin/srv","args":["--flag","a b","\"q\""],"env":{"TOKEN":"secret-value"}},
		"bad":{"command":["x"],"args":[1]}}}`)
	write(t, filepath.Join(p.Home, ".config", "opencode", "opencode.jsonc"), `{
		// comment with "quotes"
		"mcp": {"oc": {"type":"local","command":["npx","-y","pkg with space"],"enabled":false,},},
	}`)
	write(t, filepath.Join(p.Root, ".mcp.json"), `{"mcpServers":{"shared":{"command":"project-exe","args":[]},"remote":{"type":"http","url":"https://example.invalid/mcp"},"empty":{}}}`)
	write(t, filepath.Join(p.Root, "opencode.json"), `{not json`)
	backend := &Backend{MCP: map[string]json.RawMessage{"remote": json.RawMessage(`{"url":"https://backend.invalid/mcp"}`)}}
	res := LoadMCP(p, backend)
	by := map[string]MCPServer{}
	for _, s := range res.Servers {
		by[s.Name] = s
	}
	if got := by["shared"]; got.Scope != ScopeProject || !reflect.DeepEqual(got.Config.Command, []string{"project-exe"}) {
		t.Fatalf("shared %+v", got)
	}
	if got := by["spaced"].Config.Command; !reflect.DeepEqual(got, []string{"/Applications/My Tool/bin/srv", "--flag", "a b", `"q"`}) {
		t.Fatalf("spaced %q", got)
	}
	if got := by["oc"]; !reflect.DeepEqual(got.Config.Command, []string{"npx", "-y", "pkg with space"}) || got.Config.Enabled == nil || *got.Config.Enabled {
		t.Fatalf("oc %+v", got)
	}
	if got := by["remote"]; got.Scope != ScopeBackend || got.Config.URL != "https://backend.invalid/mcp" {
		t.Fatalf("remote %+v", got)
	}
	if len(res.Servers) != 4 {
		t.Fatalf("servers %d", len(res.Servers))
	}
	var issues []string
	for _, i := range res.Issues {
		s := i.String()
		if strings.Contains(s, "secret-value") {
			t.Fatal("issue leaks env value")
		}
		issues = append(issues, s)
	}
	joined := strings.Join(issues, "\n")
	for _, w := range []string{`"bad"`, `"empty"`, "opencode.json: invalid JSON"} {
		if !strings.Contains(joined, w) {
			t.Fatalf("missing issue %s in\n%s", w, joined)
		}
	}
}

func TestLoadEmptyFolder(t *testing.T) {
	c := Load(paths(t), nil)
	if !strings.HasPrefix(c.SystemPrompt, BehaviorPrompt) || strings.Contains(c.SystemPrompt, "# Project rules") || len(c.SkillDirs) != 0 || len(c.MCP.Servers) != 0 || len(c.MCP.Issues) != 0 {
		t.Fatalf("%+v", c)
	}
}
