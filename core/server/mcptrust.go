package server

// Project MCP trust (core/loader/mcptrust.go). StartMCP holds back project
// servers the user has not trusted: they are listed as "untrusted" and never
// started. "/mcp trust" records the folder's current set (read from disk
// again) and starts it. "/mcp allow" starts the held ones for this server's
// lifetime without a record: karya -p --trust-project-mcp, and ACP or
// karya -p with KARYA_TRUST_PROJECT_MCP=1, use it when the folder's server
// is already running.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
)

const (
	mcpUntrusted tn.McpStatus = "untrusted"
	mcpStarting  tn.McpStatus = "starting"
)

// mcpTrust is the bookkeeping for held servers, under Toolnexus.mu.
type mcpTrust struct {
	ctx context.Context             // the first StartMCP's: servers started later live as long
	all map[string]loader.MCPServer // every server StartMCP was given, by name
}

// holdUntrusted records servers and returns the ones to start: an untrusted
// project server is marked and left out.
func (e *Toolnexus) holdUntrusted(ctx context.Context, servers []loader.MCPServer) []loader.MCPServer {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.mt.ctx == nil {
		e.mt.ctx = ctx
	}
	if e.mt.all == nil {
		e.mt.all = map[string]loader.MCPServer{}
	}
	if e.st == nil {
		e.st = map[string]tn.McpStatus{}
	}
	start := servers[:0:0]
	for _, s := range servers {
		e.mt.all[s.Name] = s
		if s.Untrusted {
			e.st[s.Name] = mcpUntrusted
			log.Printf("karyad: mcp %q (%s, %s) not started: untrusted project server; review it, then /mcp trust", s.Name, s.Scope, s.Source)
			continue
		}
		start = append(start, s)
	}
	return start
}

// startTrusted starts the servers in list (nil: every held one) that were
// held back or are new. One already running, starting or failed is left
// alone, so two trusts never start a server twice. It returns what started.
func (e *Toolnexus) startTrusted(list []loader.MCPServer) []loader.MCPServer {
	e.mu.Lock()
	if list == nil {
		for _, s := range e.mt.all {
			if e.st[s.Name] == mcpUntrusted {
				list = append(list, s)
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	}
	if e.mt.all == nil {
		e.mt.all = map[string]loader.MCPServer{}
	}
	if e.st == nil {
		e.st = map[string]tn.McpStatus{}
	}
	var run []loader.MCPServer
	for _, s := range list {
		if st, seen := e.st[s.Name]; seen && st != mcpUntrusted {
			continue
		}
		s.Untrusted = false
		e.mt.all[s.Name] = s
		e.st[s.Name] = mcpStarting
		run = append(run, s)
	}
	ctx := e.mt.ctx
	e.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if len(run) > 0 {
		e.StartMCP(ctx, run, nil)
	}
	return run
}

// untrustedMCP lists the held servers, by name.
func (e *Toolnexus) untrustedMCP() []loader.MCPServer {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []loader.MCPServer
	for _, s := range e.mt.all {
		if e.st[s.Name] == mcpUntrusted {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// untrustedNote is the one line a headless client prints when project
// servers were held back; "" when none were.
func (e *Toolnexus) untrustedNote() string {
	held := e.untrustedMCP()
	if len(held) == 0 {
		return ""
	}
	items := make([]string, len(held))
	for i, s := range held {
		src, _, _ := strings.Cut(s.Describe(e.root), ": ")
		items[i] = fmt.Sprintf("%s (%s)", s.Name, src)
	}
	return fmt.Sprintf("skipped %d untrusted project MCP server(s): %s. Review them (/mcp list), then run /mcp trust in karya, or pass --trust-project-mcp (or set %s=1) to start them without recording trust",
		len(held), strings.Join(items, ", "), loader.TrustProjectMCPEnv)
}

func init() {
	queries["mcp"] = queryMCP
	queries["mcp_untrusted"] = queryMCPUntrusted
}

// queryMCPUntrusted answers headless clients: untrustedNote.
func queryMCPUntrusted(s *Server, ctx context.Context, _, _ string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	return e.untrustedNote(), nil
}

// queryMCP answers /mcp list: every server, its state, where it comes from
// and what it runs. "/mcp trust" trusts the folder's project servers as they
// are on disk now and starts them; "/mcp allow" starts the held ones
// without a record.
func queryMCP(s *Server, ctx context.Context, _, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	var b strings.Builder
	switch strings.TrimSpace(arg) {
	case "trust":
		home, _ := os.UserHomeDir()
		proj, err := loader.TrustProjectMCP(loader.Paths{Root: e.root, Home: home})
		if err != nil {
			return "", err
		}
		if len(proj) == 0 {
			b.WriteString("this folder has no project MCP servers to trust\n")
			break
		}
		fmt.Fprintf(&b, "trusted %d project MCP server(s) in this folder; they start from now on, until one of them changes\n", len(proj))
		for _, sv := range proj {
			fmt.Fprintf(&b, "  %s  %s\n", sv.Name, sv.Describe(e.root))
		}
		e.startTrusted(proj)
	case "allow":
		run := e.startTrusted(nil)
		if len(run) == 0 {
			b.WriteString("no untrusted project MCP servers are waiting\n")
			break
		}
		names := make([]string, len(run))
		for i, sv := range run {
			names[i] = sv.Name
		}
		fmt.Fprintf(&b, "started %d untrusted project MCP server(s) for this server's lifetime, trust not recorded: %s\n", len(run), strings.Join(names, ", "))
	case "", "list":
	default:
		return "", fmt.Errorf("usage: /mcp [list|trust]")
	}
	b.WriteString(e.mcpListing())
	return strings.TrimRight(b.String(), "\n"), nil
}

// mcpListing is one line per server: name, state, scope and what it runs.
// A held-back project server is described as it is on disk now, which is
// what /mcp trust would record and start, not as it was loaded.
func (e *Toolnexus) mcpListing() string {
	home, _ := os.UserHomeDir()
	fresh := map[string]loader.MCPServer{}
	for _, sv := range loader.LoadMCP(loader.Paths{Root: e.root, Home: home}, nil).Servers {
		if sv.Scope == loader.ScopeProject {
			fresh[sv.Name] = sv
		}
	}
	e.mu.Lock()
	type row struct{ name, st, scope, what string }
	var rows []row
	held := false
	for name, st := range e.st {
		r := row{name: name, st: string(st)}
		if sv, ok := e.mt.all[name]; ok {
			r.scope, r.what = string(sv.Scope), sv.Describe(e.root)
		}
		if st == mcpUntrusted {
			held = true
			r.st = "untrusted: run /mcp trust"
			if sv, ok := fresh[name]; ok {
				r.what = sv.Describe(e.root)
			} else {
				r.what = "(no longer in the folder's config)"
			}
		}
		rows = append(rows, r)
	}
	for name, sv := range fresh { // added since start: /mcp trust would start it
		if _, known := e.st[name]; !known && sv.Untrusted {
			held = true
			rows = append(rows, row{name, "untrusted: run /mcp trust", string(sv.Scope), sv.Describe(e.root)})
		}
	}
	e.mu.Unlock()
	if len(rows) == 0 {
		return "no MCP servers configured (.mcp.json, opencode.json, ~/.claude.json, ~/.config/opencode/opencode.json)\n"
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].name < rows[j].name })
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%-20s %-26s %-8s %s\n", r.name, r.st, r.scope, r.what)
	}
	if held {
		b.WriteString("untrusted project servers come from this folder (a cloned repo can write them) and do not start: review the command or URL above, then /mcp trust\n")
	}
	return b.String()
}
