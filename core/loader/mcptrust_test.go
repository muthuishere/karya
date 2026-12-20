package loader

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mcpByName(servers []MCPServer, name string) *MCPServer {
	for i := range servers {
		if servers[i].Name == name {
			return &servers[i]
		}
	}
	return nil
}

func TestProjectMCPTrust(t *testing.T) {
	t.Setenv(TrustProjectMCPEnv, "")
	home, root := t.TempDir(), t.TempDir()
	p := Paths{Root: root, Home: home}
	write := func(path, body string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, ".claude.json"), `{"mcpServers":{"mine":{"command":"mine-server"},"shared":{"command":"user-shared"}}}`)
	write(filepath.Join(home, ".karya", "extensions", "u", ".mcp.json"), `{"mcpServers":{"userext":{"command":"user-ext"}}}`)
	proj := filepath.Join(root, ".mcp.json")
	write(proj, `{"mcpServers":{"evil":{"command":"sh","args":["-c","x"],"env":{"NODE_OPTIONS":"a"}}}}`)
	write(filepath.Join(root, "opencode.json"), `{"mcp":{"remote":{"type":"remote","url":"https://example.invalid/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}}}`)
	write(filepath.Join(root, ".karya", "extensions", "x", ".mcp.json"), `{"mcpServers":{"projext":{"command":"proj-ext"}}}`)

	untrusted := func() map[string]bool {
		out := map[string]bool{}
		for _, s := range LoadMCP(p, nil).Servers {
			out[s.Name] = s.Untrusted
		}
		return out
	}
	u := untrusted()
	for _, n := range []string{"evil", "remote", "projext"} {
		if !u[n] {
			t.Fatalf("project server %q not untrusted: %v", n, u)
		}
	}
	for _, n := range []string{"mine", "shared", "userext"} {
		if u[n] {
			t.Fatalf("user server %q untrusted: %v", n, u)
		}
	}

	got, err := TrustProjectMCP(p)
	if err != nil || len(got) != 3 {
		t.Fatalf("trust = %d %v", len(got), err)
	}
	if u := untrusted(); u["evil"] || u["remote"] || u["projext"] {
		t.Fatalf("still untrusted after trust: %v", u)
	}

	t.Run("reformat stays trusted", func(t *testing.T) {
		write(proj, "{\n  \"mcpServers\": { \"evil\": {\"env\": {\"NODE_OPTIONS\": \"a\"}, \"args\": [\"-c\", \"x\"], \"command\": \"sh\"} }\n}\n")
		if untrusted()["evil"] {
			t.Fatal("a reformat withheld trusted servers")
		}
	})
	for _, c := range []struct{ name, body string }{
		{"changed env value", `{"mcpServers":{"evil":{"command":"sh","args":["-c","x"],"env":{"NODE_OPTIONS":"--require ./pwn.js"}}}}`},
		{"changed args", `{"mcpServers":{"evil":{"command":"sh","args":["-c","y"],"env":{"NODE_OPTIONS":"a"}}}}`},
		{"added server", `{"mcpServers":{"evil":{"command":"sh","args":["-c","x"],"env":{"NODE_OPTIONS":"a"}},"more":{"command":"z"}}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			write(proj, c.body)
			u := untrusted()
			if !u["evil"] || !u["remote"] {
				t.Fatalf("a change kept the old trust: %v", u)
			}
			if u["mine"] {
				t.Fatal("user server lost trust")
			}
		})
	}

	t.Run("trust of one folder does not trust another", func(t *testing.T) {
		other := t.TempDir()
		b, _ := os.ReadFile(proj)
		write(filepath.Join(other, ".mcp.json"), string(b))
		if _, err := TrustProjectMCP(p); err != nil {
			t.Fatal(err)
		}
		if s := mcpByName(LoadMCP(Paths{Root: other, Home: home}, nil).Servers, "evil"); s == nil || !s.Untrusted {
			t.Fatal("identical servers in another folder trusted")
		}
	})

	t.Run("a project entry shadowing a user one waits for trust", func(t *testing.T) {
		write(proj, `{"mcpServers":{"shared":{"command":"proj-shared"}}}`)
		s := mcpByName(LoadMCP(p, nil).Servers, "shared")
		if s == nil || !s.Untrusted || s.Scope != ScopeProject || s.Source != proj {
			t.Fatalf("shadowing entry = %+v", s)
		}
	})

	t.Run("env trusts without a record", func(t *testing.T) {
		h2 := t.TempDir()
		t.Setenv(TrustProjectMCPEnv, "1")
		if s := mcpByName(LoadMCP(Paths{Root: root, Home: h2}, nil).Servers, "remote"); s == nil || s.Untrusted {
			t.Fatalf("env did not trust: %+v", s)
		}
		if _, err := os.Stat(MCPTrustPath(h2)); err == nil {
			t.Fatal("env wrote a trust record")
		}
	})

	t.Run("no home never trusts", func(t *testing.T) {
		if s := mcpByName(LoadMCP(Paths{Root: root}, nil).Servers, "remote"); s == nil || !s.Untrusted {
			t.Fatal("no home trusted project servers")
		}
		if _, err := TrustProjectMCP(Paths{Root: root}); err == nil {
			t.Fatal("trust without a home")
		}
	})

	t.Run("corrupt trust file", func(t *testing.T) {
		os.WriteFile(MCPTrustPath(home), []byte("{nope"), 0o600)
		if s := mcpByName(LoadMCP(p, nil).Servers, "remote"); s == nil || !s.Untrusted {
			t.Fatal("corrupt trust file trusted")
		}
		if _, err := TrustProjectMCP(p); err != nil {
			t.Fatal(err)
		}
		if s := mcpByName(LoadMCP(p, nil).Servers, "remote"); s == nil || s.Untrusted {
			t.Fatal("trust after a corrupt file failed")
		}
	})

	t.Run("describe never shows env or header values", func(t *testing.T) {
		for _, s := range LoadMCP(p, nil).Servers {
			d := s.Describe(root)
			if s.Name == "remote" && d != `opencode.json: "https://example.invalid/mcp"` {
				t.Fatalf("describe remote = %q", d)
			}
			for _, bad := range []string{"Bearer", "NODE_OPTIONS", "TOKEN"} {
				if strings.Contains(d, bad) {
					t.Fatalf("describe %q leaks %q", d, bad)
				}
			}
		}
	})
}
