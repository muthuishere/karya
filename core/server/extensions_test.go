package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeExt(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func skillMD(name, desc string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n---\nbody of " + name + "\n"
}

func agentMD(name, desc string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n---\nYou are " + name + ".\n"
}

// An extension's skill and agent type are loaded; a project definition of
// the same name wins; a disabled extension adds nothing.
func TestExtensionSkillsAndAgentsLoadBelowProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	ext := filepath.Join(root, ".karya", "extensions", "pack")
	writeExt(t, filepath.Join(ext, "skills", "ext-only", "SKILL.md"), skillMD("ext-only", "from the extension"))
	writeExt(t, filepath.Join(ext, "skills", "clash", "SKILL.md"), skillMD("clash", "EXTENSION clash"))
	writeExt(t, filepath.Join(root, ".agents", "skills", "clash", "SKILL.md"), skillMD("clash", "PROJECT clash"))
	writeExt(t, filepath.Join(ext, "agents", "ext-agent.md"), agentMD("ext-agent", "from the extension"))
	writeExt(t, filepath.Join(ext, "agents", "reviewer.md"), agentMD("reviewer", "EXTENSION reviewer"))
	writeExt(t, filepath.Join(root, ".karya", "agents", "reviewer.md"), agentMD("reviewer", "PROJECT reviewer"))
	off := filepath.Join(root, ".karya", "extensions", "off")
	writeExt(t, filepath.Join(off, "disabled"), "")
	writeExt(t, filepath.Join(off, "skills", "off-skill", "SKILL.md"), skillMD("off-skill", "never loaded"))
	writeExt(t, filepath.Join(off, "agents", "off-agent.md"), agentMD("off-agent", "never loaded"))

	e := engineAt(t, root, Provider{})
	if !e.skills.has("ext-only") {
		t.Fatalf("extension skill not loaded: %+v", e.skills.all())
	}
	if e.skills.has("off-skill") {
		t.Fatal("a disabled extension's skill was loaded")
	}
	for _, s := range e.skills.all() {
		if s.Name == "clash" && s.Description != "PROJECT clash" {
			t.Fatalf("clash skill = %q, want the project's", s.Description)
		}
	}

	does := map[string]string{}
	for _, ty := range subagentTypes(nil, agentDirs(root)) {
		does[ty.Name] = ty.Does
	}
	if does["ext-agent"] != "from the extension" {
		t.Fatalf("extension agent type not loaded: %v", does)
	}
	if does["reviewer"] != "PROJECT reviewer" {
		t.Fatalf("reviewer = %q, want the project's", does["reviewer"])
	}
	if _, ok := does["off-agent"]; ok {
		t.Fatal("a disabled extension's agent was loaded")
	}
}

// A user definition wins over a user extension's, for agents and commands;
// the extensions query reports what each extension holds.
func TestExtensionsQueryAndUserWins(t *testing.T) {
	proj := t.TempDir()
	h := start(t, reply{texts: []string{"ok"}}, reply{texts: []string{"ok"}}, func(s *Server) { s.Root = proj })
	home := os.Getenv("HOME")
	ext := filepath.Join(home, ".karya", "extensions", "pack")
	writeExt(t, filepath.Join(ext, "extension.json"), `{"name":"Pack","description":"a test pack","version":"1.2.3"}`)
	writeExt(t, filepath.Join(ext, "skills", "s1", "SKILL.md"), skillMD("s1", "one"))
	writeExt(t, filepath.Join(ext, "agents", "reviewer.md"), agentMD("reviewer", "EXTENSION reviewer"))
	writeExt(t, filepath.Join(home, ".karya", "agents", "reviewer.md"), agentMD("reviewer", "USER reviewer"))
	writeExt(t, filepath.Join(ext, "commands", "hello.md"), "EXTENSION hello\n")
	writeExt(t, filepath.Join(ext, "commands", "extcmd.md"), "extension only\n")
	writeExt(t, filepath.Join(home, ".karya", "commands", "hello.md"), "USER hello\n")
	writeExt(t, filepath.Join(ext, "karya.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	writeExt(t, filepath.Join(ext, ".mcp.json"), `{"mcpServers":{"a":{"command":"x"},"b":{"command":"y"}}}`)
	writeExt(t, filepath.Join(home, ".karya", "extensions", "broken", "extension.json"), `{not json`)
	writeExt(t, filepath.Join(proj, ".karya", "extensions", "zoff", "extension.json"), `{"disabled":true}`)

	for _, ty := range subagentTypes(nil, agentDirs(h.root)) {
		if ty.Name == "reviewer" && ty.Does != "USER reviewer" {
			t.Fatalf("reviewer = %q, want the user's", ty.Does)
		}
	}
	set := h.srv.commandSet()
	if c, ok := set.Find("hello"); !ok || !strings.Contains(c.Path, filepath.Join(".karya", "commands")) {
		t.Fatalf("/hello = %+v, want the user's own", c)
	}
	if _, ok := set.Find("extcmd"); !ok {
		t.Fatalf("extension command not found: %+v", set)
	}

	out := h.dial(t).query("extensions", "", "").Output
	for _, want := range []string{
		"pack (user) 1.2.3  1 skills, 1 agents, 2 commands, 1 hooks, 2 mcp servers  a test pack",
		"broken (user)", "problem: extension.json:",
		"zoff (project)  disabled",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("extensions output lacks %q:\n%s", want, out)
		}
	}
}
