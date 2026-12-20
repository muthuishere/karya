package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/providers"
	tn "github.com/muthuishere/toolnexus/golang"
)

func testCatalog(t *testing.T, names ...string) (*skillCatalog, *toolUsage) {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		os.MkdirAll(filepath.Join(dir, n), 0o755)
		os.WriteFile(filepath.Join(dir, n, "SKILL.md"), []byte("---\nname: "+n+"\ndescription: does "+n+" things\n---\nbody of "+n+"\n"), 0o644)
	}
	u := openUsage(t.TempDir())
	return loadSkillCatalog([]string{dir}, u, nil), u
}

func TestSkillPromptListsOnlyMostUsed(t *testing.T) {
	names := []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "aos"}
	c, u := testCatalog(t, names...)
	// 8 test skills + the bundled karya skill, which is pinned and so the only one listed.
	if p := c.prompt(); !strings.Contains(p, "9 skills") || strings.Count(p, "**") != 2 || !strings.Contains(p, "**karya**") {
		t.Fatalf("unused skills should not be listed: %q", p)
	}
	for i, n := range names[:7] {
		for k := 0; k <= i; k++ {
			u.inc("skill:" + n)
		}
	}
	p := c.prompt()
	for _, n := range []string{"a7", "a6", "a5", "a4", "a3"} {
		if !strings.Contains(p, "**"+n+"**") {
			t.Errorf("%s missing from %q", n, p)
		}
	}
	for _, n := range []string{"a1", "a2", "aos"} {
		if strings.Contains(p, "**"+n+"**") {
			t.Errorf("%s should not be listed: %q", n, p)
		}
	}
}

func TestSkillToolCountsAndSearchFinds(t *testing.T) {
	c, u := testCatalog(t, "aos", "pdf")
	tools := c.tools()
	load, search := tools[0], tools[1]
	if r, _ := load.Execute(map[string]any{"name": "aos"}, nil); r.IsError || !strings.Contains(r.Output, "body of aos") {
		t.Fatalf("load: %+v", r)
	}
	if u.get("skill:aos") != 1 {
		t.Fatal("load not counted")
	}
	if r, _ := load.Execute(map[string]any{"name": "nope"}, nil); !r.IsError || u.get("skill:nope") != 0 {
		t.Fatalf("bad name: %+v", r)
	}
	if r, _ := search.Execute(map[string]any{"query": "aos"}, nil); !strings.HasPrefix(r.Output, "aos:") || strings.Contains(r.Output, "pdf") {
		t.Fatalf("search: %q", r.Output)
	}
}

func TestSkillHint(t *testing.T) {
	c, _ := testCatalog(t, "aos")
	ev := func(out string, isErr bool) tn.AfterToolEvent {
		return tn.AfterToolEvent{Result: tn.ToolResult{Output: out, IsError: isErr}}
	}
	for _, x := range []struct {
		out  string
		err  bool
		want bool
	}{
		{"Unknown tool: aos", true, true},
		{"tool_search: no such tool: window, aos", true, true},
		{"Unknown tool: nope", true, false},
		{"tool_search: no such tool: window", true, false},
		{"Unknown tool: aos", false, false},
		{"some other failure", true, false},
	} {
		h := skillHint(c, ev(x.out, x.err))
		if (h != "") != x.want || x.want && !strings.Contains(h, `{"name": "aos"}`) {
			t.Errorf("%q err=%v: hint %q", x.out, x.err, h)
		}
	}
}

func TestLocalProvidersListFirst(t *testing.T) {
	r := &providers.Registry{P: map[string]*providers.Provider{
		"openrouter": {BaseURL: "https://openrouter.ai/api/v1"},
		"ollama":     {BaseURL: "http://localhost:11434/v1"},
		"claude":     {},
		"lmstudio":   {BaseURL: "http://127.0.0.1:1234/v1"},
	}}
	got := strings.Join(localFirst(r, []string{"claude", "openrouter", "ollama", "lmstudio"}), ",")
	if got != "ollama,lmstudio,claude,openrouter" {
		t.Fatal(got)
	}
}

func TestPinnedSkillsAlwaysListed(t *testing.T) {
	c, u := testCatalog(t, "a1", "a2", "a3", "a4", "a5", "a6", "aos")
	c.pinned = []string{"aos", "not-installed"}
	for _, n := range []string{"a1", "a2", "a3", "a4", "a5", "a6"} {
		u.inc("skill:" + n)
	}
	u.inc("skill:aos")
	p := c.prompt()
	if !strings.Contains(p, "**aos**") || strings.Index(p, "**aos**") > strings.Index(p, "**a1**") {
		t.Fatalf("pinned aos not first: %q", p)
	}
	if n := strings.Count(p, "- **"); n != 6 {
		t.Fatalf("want aos + 5 most used, got %d: %q", n, p)
	}
	if strings.Contains(p, "not-installed") {
		t.Fatal("listed a skill that is not installed")
	}
}

func TestReadPinnedSkills(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(home, ".karya"), 0o755)
	os.MkdirAll(filepath.Join(root, ".karya"), 0o755)
	os.WriteFile(filepath.Join(home, ".karya", "skills.json"), []byte(`{"pinned":["aos","pdf"]}`), 0o644)
	os.WriteFile(filepath.Join(root, ".karya", "skills.json"), []byte(`{"pinned":["pdf","repo"]}`), 0o644)
	if got := strings.Join(readPinnedSkills(home, root), ","); got != "aos,pdf,repo" {
		t.Fatal(got)
	}
}

func TestBuiltinKaryaSkill(t *testing.T) {
	c := loadSkillCatalog(nil, nil, nil)
	if !c.has("karya") {
		t.Fatal("bundled karya skill not loaded")
	}
	s := c.src.Skills["karya"]
	if !strings.Contains(s.Description, "provider") || !strings.Contains(s.Content, "gh issue create") {
		t.Fatalf("karya skill content wrong: %q", s.Description)
	}
	if p := c.prompt(); !strings.Contains(p, "**karya**") {
		t.Fatalf("karya not pinned in prompt:\n%s", p)
	}
}
