package loader

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/extensions"
)

// MCPServer is one normalized server with its provenance. Config.Command is
// the argv (Claude command string + args, or the OpenCode array), never a
// shell string. Env values are kept for Toolnexus and never logged.
type MCPServer struct {
	Name   string
	Scope  Scope
	Source string // file path, or "backend"
	Config tn.ServerConfig
	// Untrusted: a project server whose folder set the user has not trusted
	// (mcptrust.go). The server never starts it.
	Untrusted bool
}

// MCPIssue is a file or entry that was skipped. Detail never contains env or
// header values.
type MCPIssue struct {
	Source string
	Name   string // empty for a file-level problem
	Detail string
}

// MCPResult is the merged list plus what was skipped.
type MCPResult struct {
	Servers []MCPServer // sorted by name
	Issues  []MCPIssue
}

type mcpFile struct {
	scope Scope
	path  string
	key   string // "mcpServers" (Claude) or "mcp" (OpenCode)
}

// MCPFiles lists the config files read, lowest precedence first. Within a
// scope Claude comes before OpenCode, so OpenCode wins a same-scope name tie.
func MCPFiles(p Paths) []mcpFile {
	oc := func(dir string) string {
		if j := filepath.Join(dir, "opencode.jsonc"); fileExists(j) && !fileExists(filepath.Join(dir, "opencode.json")) {
			return j
		}
		return filepath.Join(dir, "opencode.json")
	}
	var files []mcpFile
	exts := extensions.Active(p.Home, p.Root)
	for i := len(exts) - 1; i >= 0; i-- { // extensions are the lowest; the first listed wins among them
		scope := ScopeUser
		if exts[i].Scope == extensions.ScopeProject {
			scope = ScopeProject
		}
		files = append(files, mcpFile{scope, filepath.Join(exts[i].Dir, ".mcp.json"), "mcpServers"})
	}
	return append(files, []mcpFile{
		{ScopeUser, filepath.Join(p.Home, ".claude.json"), "mcpServers"},
		{ScopeUser, oc(filepath.Join(p.Home, ".config", "opencode")), "mcp"},
		{ScopeProject, filepath.Join(p.Root, ".mcp.json"), "mcpServers"},
		{ScopeProject, oc(p.Root), "mcp"},
	}...)
}

// LoadMCP merges user, project, then backend servers by name; a later scope
// replaces the whole entry. A malformed file or entry is reported and
// skipped; the others survive. Disabled entries stay in the list (Toolnexus
// reports them as disabled and never spawns them).
func LoadMCP(p Paths, backend *Backend) MCPResult {
	merged := map[string]MCPServer{}
	var issues []MCPIssue
	for _, f := range MCPFiles(p) {
		if !fileExists(f.path) {
			continue
		}
		raw, err := os.ReadFile(f.path)
		if err != nil {
			issues = append(issues, MCPIssue{Source: f.path, Detail: "unreadable"})
			continue
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(StripJSONC(raw), &top); err != nil {
			issues = append(issues, MCPIssue{Source: f.path, Detail: "invalid JSON"})
			continue
		}
		block, ok := top[f.key]
		if !ok {
			continue
		}
		servers, is := normalize(f.scope, f.path, block)
		issues = append(issues, is...)
		for _, s := range servers {
			merged[s.Name] = s
		}
	}
	if backend != nil && len(backend.MCP) > 0 {
		b, _ := json.Marshal(backend.MCP)
		servers, is := normalize(ScopeBackend, "backend", b)
		issues = append(issues, is...)
		for _, s := range servers {
			merged[s.Name] = s
		}
	}
	out := make([]MCPServer, 0, len(merged))
	for _, s := range merged {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	markProjectMCP(p, out)
	return MCPResult{Servers: out, Issues: issues}
}

// normalize parses each entry on its own through Toolnexus' ParseMcpConfig so
// one bad entry cannot take down the rest.
func normalize(scope Scope, source string, block []byte) ([]MCPServer, []MCPIssue) {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(block, &entries); err != nil {
		return nil, []MCPIssue{{Source: source, Detail: "server block is not an object"}}
	}
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []MCPServer
	var issues []MCPIssue
	for _, name := range names {
		one, _ := json.Marshal(map[string]any{"mcpServers": map[string]json.RawMessage{name: entries[name]}})
		cfg, err := tn.ParseMcpConfig(one)
		if err != nil {
			issues = append(issues, MCPIssue{Source: source, Name: name, Detail: err.Error()})
			continue
		}
		sc := cfg[name]
		if sc.URL == "" && len(sc.Command) == 0 {
			issues = append(issues, MCPIssue{Source: source, Name: name, Detail: "no command or url"})
			continue
		}
		out = append(out, MCPServer{Name: name, Scope: scope, Source: source, Config: sc})
	}
	return out, issues
}

// ToolnexusConfig returns one server as a single-entry config for
// tn.LoadMcpWithContext, so each server connects on its own clock.
func (s MCPServer) ToolnexusConfig() tn.McpConfig {
	return tn.McpConfig{s.Name: s.Config}
}

// StripJSONC removes // and /* */ comments and trailing commas outside
// strings, so opencode.jsonc parses as JSON.
func StripJSONC(in []byte) []byte {
	var out bytes.Buffer
	inStr, esc := false, false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inStr {
			out.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch {
		case c == '"':
			inStr = true
			out.WriteByte(c)
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			if i < len(in) {
				out.WriteByte('\n')
			}
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			i += 2
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			i++
		case c == ',':
			j := i + 1
			for j < len(in) && (in[j] == ' ' || in[j] == '\t' || in[j] == '\n' || in[j] == '\r') {
				j++
			}
			if j < len(in) && (in[j] == '}' || in[j] == ']') {
				continue
			}
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.Bytes()
}

func (i MCPIssue) String() string {
	if i.Name == "" {
		return fmt.Sprintf("%s: %s", i.Source, i.Detail)
	}
	return fmt.Sprintf("%s: server %q: %s", i.Source, i.Name, i.Detail)
}
