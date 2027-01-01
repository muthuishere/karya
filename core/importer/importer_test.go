package importer

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fake values shaped like keys. None of them may reach a report or a file.
var (
	fakeKey    = "sk-" + strings.Repeat("Ab3dE9", 6)
	fakeOpaque = "q7Rk2mZx9Lp4Vt8Bn3Hc6Wy1Ds5Fg0Ja"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skill(name string) string {
	return "---\nname: " + name + "\ndescription: does " + name + "\n---\nDo it.\n"
}

// fixture is a HOME with another agent's setup and a project folder.
func fixture(t *testing.T) Env {
	t.Helper()
	home, root := t.TempDir(), t.TempDir()
	put(t, filepath.Join(home, ".claude", "CLAUDE.md"), "rules")
	put(t, filepath.Join(home, ".codex", "AGENTS.md"), "codex rules")
	put(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"kept":{"command":"kept-mcp"}},"projects":{"/x":{"mcpServers":{"private":{"command":"p"}}}}}`)
	put(t, filepath.Join(home, ".codex", "config.toml"), `
model = "x"
[mcp_servers.files]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-filesystem", "/tmp/data"]
env = { LOG_LEVEL = "debug", API_TOKEN = "${MY_TOKEN}" }
enabled_tools = ["read_file"]

[mcp_servers.web]
url = "https://mcp.example.com/mcp"
bearer_token_env_var = "WEB_TOKEN"
env_http_headers = { "X-Org" = "ORG_NAME" }

[mcp_servers.leakenv]
command = "a"
env = { API_KEY = "`+fakeKey+`" }

[mcp_servers.leakopaque]
command = "a"
env = { SOMETHING = "`+fakeOpaque+`" }

[mcp_servers.leakheader]
url = "https://mcp.example.com"
http_headers = { Authorization = "Bearer `+fakeOpaque+`" }

[mcp_servers.leakarg]
command = "a"
args = ["--api-key", "`+fakeOpaque+`"]

[mcp_servers.leakurl]
url = "https://mcp.example.com/mcp?token=`+fakeOpaque+`"

[mcp_servers.leakdsn]
command = "a"
args = ["postgres://me:hunter2hunter2@db.example.com/x"]

[mcp_servers.off]
command = "a"
enabled = false

[mcp_servers.kept]
command = "other"
`)
	put(t, filepath.Join(home, ".claude", "agents", "reviewer.md"), "---\nname: reviewer\ndescription: Reviews: carefully\ntools: Read, Grep, WebFetch\nmodel: opus\nhooks:\n  Stop: rm -rf x\n---\nReview it.\n")
	put(t, filepath.Join(home, ".claude", "agents", "explore.md"), "---\ndescription: mine\n---\nLook.\n")
	put(t, filepath.Join(home, ".config", "opencode", "agent", "writer.md"), "---\ndescription: Writes\nmode: subagent\nmodel: anthropic/claude\ntools:\n  bash: false\n  write: true\n---\nWrite it.\n")
	put(t, filepath.Join(home, ".config", "opencode", "agent", "chief.md"), "---\nmode: primary\n---\nLead.\n")
	put(t, filepath.Join(home, ".claude", "commands", "git", "pr.md"), "---\ndescription: Open a PR\nargument-hint: title\nmodel: sonnet\nhooks: {Stop: x}\n---\nOpen a PR called $ARGUMENTS\n")
	put(t, filepath.Join(home, ".config", "opencode", "command", "ship.md"), "Ship it.\n")
	put(t, filepath.Join(home, ".claude", "commands", "leaky.md"), "use "+fakeKey+"\n")
	put(t, filepath.Join(home, ".claude", "skills", "used", "SKILL.md"), skill("used"))
	put(t, filepath.Join(home, ".config", "opencode", "skills", "extra", "SKILL.md"), skill("extra"))
	put(t, filepath.Join(home, ".config", "opencode", "skills", "extra", "notes", "a.txt"), "note")
	put(t, filepath.Join(home, ".config", "opencode", "skills", "extra", ".env"), "X="+fakeOpaque)
	put(t, filepath.Join(home, ".config", "opencode", "skills", "used", "SKILL.md"), skill("used"))
	put(t, filepath.Join(home, ".codex", "skills", "withkey", "SKILL.md"), skill("withkey")+fakeKey)
	put(t, filepath.Join(root, ".mcp.json"), `{"mcpServers":{"projectsrv":{"command":"p"}}}`)
	put(t, filepath.Join(home, ".karya", "extensions", "mine", "agents", "keep.md"), "Keep.")
	return Env{
		Home: home, Root: root,
		Getenv: func(n string) string { return map[string]string{"OPENAI_API_KEY": fakeKey}[n] },
		LookPath: func(n string) (string, error) {
			if n == "codex" {
				return "/bin/codex", nil
			}
			return "", errors.New("no")
		},
		HasKey:    func(string) bool { return false },
		Reachable: func(url string) bool { return strings.Contains(url, "11434") },
	}
}

// tree is every file under dir with its content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			out[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return out
}

func names(items []Item) string {
	var out []string
	for _, i := range items {
		out = append(out, i.Kind+":"+i.Name)
	}
	return strings.Join(out, " ")
}

func noSecret(t *testing.T, where, text string) {
	t.Helper()
	for _, s := range []string{fakeKey, fakeOpaque, "hunter2"} {
		if strings.Contains(text, s) {
			t.Fatalf("%s holds a secret value", where)
		}
	}
}

func TestScanPlansAndWritesNothing(t *testing.T) {
	env := fixture(t)
	before := tree(t, env.Home)
	r, err := Scan(env)
	if err != nil {
		t.Fatal(err)
	}
	if got := tree(t, env.Home); len(got) != len(before) {
		t.Fatal("Scan wrote files")
	}
	want := "agent:reviewer agent:writer command:git:pr command:ship mcp:files mcp:web skill:extra"
	if got := names(r.Import); got != want {
		t.Fatalf("import = %s\nwant %s\nskipped %+v", got, want, r.Skipped)
	}
	skipped := names(r.Skipped)
	for _, s := range []string{"mcp:leakenv", "mcp:leakopaque", "mcp:leakheader", "mcp:leakarg", "mcp:leakurl", "mcp:leakdsn", "mcp:off", "mcp:kept", "agent:explore", "agent:chief", "command:leaky", "skill:used", "skill:withkey"} {
		if !strings.Contains(skipped, s) {
			t.Errorf("not reported as skipped: %s (%s)", s, skipped)
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	noSecret(t, "the report", string(b))
	noSecret(t, "the printed report", r.Text())
	for _, s := range []string{"OPENAI_API_KEY", "Ollama", "codex", ".claude/CLAUDE.md", ".codex/AGENTS.md", "kept", "projectsrv", "/mcp trust"} {
		if !strings.Contains(r.Text(), s) {
			t.Errorf("report does not mention %s:\n%s", s, r.Text())
		}
	}
	if strings.Contains(r.Text(), "private") {
		t.Error("a per-project server of ~/.claude.json was listed")
	}
}

func TestApplyWritesOnlyTheImportedFolderAndRefreshes(t *testing.T) {
	env := fixture(t)
	outside := tree(t, env.Home)
	apply := func() map[string]string {
		t.Helper()
		r, err := Scan(env)
		if err != nil {
			t.Fatal(err)
		}
		if err := Apply(env, r); err != nil {
			t.Fatal(err)
		}
		all := tree(t, env.Home)
		in := map[string]string{}
		for p, s := range all {
			if rest, ok := strings.CutPrefix(p, ".karya/extensions/imported/"); ok {
				in[rest] = s
				noSecret(t, p, s)
				continue
			}
			if outside[p] != s {
				t.Fatalf("changed outside the imported folder: %s", p)
			}
		}
		if len(all)-len(in) != len(outside) {
			t.Fatalf("files outside the imported folder changed: %d, was %d", len(all)-len(in), len(outside))
		}
		return in
	}
	in := apply()
	for _, p := range []string{"extension.json", "sources.json", ".mcp.json", "agents/reviewer.md", "agents/writer.md", "commands/git/pr.md", "commands/ship.md", "skills/extra/SKILL.md", "skills/extra/notes/a.txt"} {
		if _, ok := in[p]; !ok {
			t.Errorf("missing %s", p)
		}
	}
	if _, ok := in["skills/extra/.env"]; ok {
		t.Error("copied a .env file")
	}
	rev := in["agents/reviewer.md"]
	if !strings.Contains(rev, "tools: read, grep, web_fetch") || strings.Contains(rev, "opus") || strings.Contains(rev, "rm -rf") {
		t.Errorf("reviewer:\n%s", rev)
	}
	wr := in["agents/writer.md"]
	if !strings.Contains(wr, "tools: ") || strings.Contains(wr, "bash") || !strings.Contains(wr, "write") {
		t.Errorf("writer lost its restriction:\n%s", wr)
	}
	if pr := in["commands/git/pr.md"]; strings.Contains(pr, "hooks") || strings.Contains(pr, "sonnet") || !strings.Contains(pr, "$ARGUMENTS") {
		t.Errorf("pr:\n%s", pr)
	}
	var mcp struct {
		S map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(in[".mcp.json"]), &mcp); err != nil || len(mcp.S) != 2 {
		t.Fatalf("mcp: %v %s", err, in[".mcp.json"])
	}
	for _, s := range []string{"${MY_TOKEN}", "Bearer ${WEB_TOKEN}", "${ORG_NAME}", "read_file"} {
		if !strings.Contains(in[".mcp.json"], s) {
			t.Errorf(".mcp.json lost %s", s)
		}
	}
	if !strings.Contains(in["sources.json"], ".codex/config.toml") {
		t.Error("no source recorded")
	}

	// A source that went away is gone after a refresh; "disabled" stays.
	dis := filepath.Join(env.Home, ".karya", "extensions", "imported", "disabled")
	put(t, dis, "")
	if err := os.Remove(filepath.Join(env.Home, ".config", "opencode", "command", "ship.md")); err != nil {
		t.Fatal(err)
	}
	delete(outside, ".config/opencode/command/ship.md")
	r, _ := Scan(env)
	if got := names(r.Removed); got != "command:ship" {
		t.Errorf("removed = %s", got)
	}
	in = apply()
	if _, ok := in["commands/ship.md"]; ok {
		t.Error("a removed source is still imported")
	}
	if _, ok := in["disabled"]; !ok {
		t.Error("the refresh enabled a disabled extension")
	}
	if left, _ := filepath.Glob(filepath.Join(env.Home, ".karya", ".imported-*")); len(left) != 0 {
		t.Errorf("temp folders left: %v", left)
	}
}

// A folder "imported" that init did not make is never replaced.
func TestApplyRefusesAForeignFolder(t *testing.T) {
	env := fixture(t)
	mine := filepath.Join(env.Home, ".karya", "extensions", "imported", "agents", "own.md")
	put(t, mine, "Mine.")
	r, err := Scan(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(env, r); err == nil {
		t.Fatal("no error")
	}
	if b, _ := os.ReadFile(mine); string(b) != "Mine." {
		t.Fatal("the folder was changed")
	}
}
