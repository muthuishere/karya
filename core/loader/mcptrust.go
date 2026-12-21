package loader

// Project MCP servers (<folder>/.mcp.json, <folder>/opencode.json[c] and a
// project extension's .mcp.json) start a program, or reach a URL with
// headers, that a cloned repo chose. They connect only after the user trusts
// this folder's exact set (/mcp trust); a change to any entry withholds the
// set again until it is trusted again. User-scope servers (~/.claude.json,
// ~/.config/opencode, ~/.karya/extensions) need no trust.
//
// The record lives in ~/.karya/mcp-trust.json: folder -> sha256 of its
// project servers' full definitions (name, file, command, args, env, cwd,
// url, headers, ...). Values are hashed, not stored: a changed env value
// (NODE_OPTIONS, PATH) or header must be trusted again too.
//
// KARYA_TRUST_PROJECT_MCP=1 in the server's environment trusts them for that
// server's lifetime without a record (CI, scripts).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/muthuishere/karya/core/osfile"
)

// TrustProjectMCPEnv is the variable that trusts project MCP servers
// without a record.
const TrustProjectMCPEnv = "KARYA_TRUST_PROJECT_MCP"

// TrustProjectMCPFromEnv reports whether TrustProjectMCPEnv is set to 1/true.
func TrustProjectMCPFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(TrustProjectMCPEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// MCPTrustPath is where trusted project MCP sets are recorded.
func MCPTrustPath(home string) string { return filepath.Join(home, ".karya", "mcp-trust.json") }

// ProjectMCPSum fingerprints the project-scope servers in servers; "" when
// there are none.
func ProjectMCPSum(servers []MCPServer) string {
	var proj []MCPServer
	for _, s := range servers {
		if s.Scope == ScopeProject {
			proj = append(proj, s)
		}
	}
	if len(proj) == 0 {
		return ""
	}
	sort.Slice(proj, func(i, j int) bool { return proj[i].Name < proj[j].Name })
	h := sha256.New()
	for _, s := range proj {
		b, _ := json.Marshal(struct {
			Name, Source string
			Config       any
		}{s.Name, s.Source, s.Config}) // map keys sorted: stable
		h.Write(b)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

var mcpTrustMu sync.Mutex

type mcpTrustFile struct {
	Folders map[string]string `json:"folders"` // absolute folder -> ProjectMCPSum
}

func readMCPTrust(home string) mcpTrustFile {
	var t mcpTrustFile
	if b, err := os.ReadFile(MCPTrustPath(home)); err == nil {
		_ = json.Unmarshal(b, &t)
	}
	if t.Folders == nil {
		t.Folders = map[string]string{}
	}
	return t
}

func absDir(root string) string {
	if a, err := filepath.Abs(root); err == nil {
		return a
	}
	return root
}

// projectMCPTrusted reports whether sum is the recorded set for root.
func projectMCPTrusted(home, root, sum string) bool {
	if home == "" || root == "" {
		return false
	}
	mcpTrustMu.Lock()
	defer mcpTrustMu.Unlock()
	return readMCPTrust(home).Folders[absDir(root)] == sum
}

// markProjectMCP sets Untrusted on project servers unless their set is
// trusted (recorded, or TrustProjectMCPEnv).
func markProjectMCP(p Paths, servers []MCPServer) {
	sum := ProjectMCPSum(servers)
	if sum == "" || TrustProjectMCPFromEnv() || projectMCPTrusted(p.Home, p.Root, sum) {
		return
	}
	for i := range servers {
		if servers[i].Scope == ScopeProject {
			servers[i].Untrusted = true
		}
	}
}

// TrustProjectMCP reads the folder's MCP config again, records its current
// project servers as trusted and returns them (empty: nothing to trust).
// What is recorded is what is on disk now, not what was loaded earlier.
func TrustProjectMCP(p Paths) ([]MCPServer, error) {
	if p.Home == "" {
		return nil, errors.New("no home directory")
	}
	var proj []MCPServer
	for _, s := range LoadMCP(p, nil).Servers {
		if s.Scope == ScopeProject {
			s.Untrusted = false
			proj = append(proj, s)
		}
	}
	sum := ProjectMCPSum(proj)
	if sum == "" {
		return nil, nil
	}
	mcpTrustMu.Lock()
	defer mcpTrustMu.Unlock()
	t := readMCPTrust(p.Home)
	t.Folders[absDir(p.Root)] = sum
	b, _ := json.MarshalIndent(t, "", "  ")
	if err := os.MkdirAll(filepath.Dir(MCPTrustPath(p.Home)), 0o700); err != nil {
		return nil, err
	}
	tmp := MCPTrustPath(p.Home) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return nil, err
	}
	return proj, osfile.Rename(tmp, MCPTrustPath(p.Home))
}

// Describe is one line naming where a server comes from and what it runs or
// reaches: the file relative to root, then every argv element or the URL,
// each quoted, uncut, so control characters or padding cannot hide part of
// a command from the user who is asked to trust it. Env and header values
// never appear.
func (s MCPServer) Describe(root string) string {
	src := s.Source
	if root != "" {
		if r, err := filepath.Rel(root, s.Source); err == nil && !strings.HasPrefix(r, "..") {
			src = r
		}
	}
	var what []string
	for _, a := range s.Config.Command {
		what = append(what, strconv.Quote(a))
	}
	if len(what) == 0 {
		what = []string{strconv.Quote(s.Config.URL)}
	}
	return src + ": " + strings.Join(what, " ")
}
