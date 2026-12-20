package server

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/wire"
)

// Inventory is what the terminal's /context panel shows. Token numbers for
// parts are estimates (characters / 4); Used and Window are reported.
type Inventory struct {
	Model    string     `json:"model"`
	Window   int        `json:"window"`
	Used     int        `json:"used"`  // last request's context, as reported (0 = no turn yet)
	Parts    []InvPart  `json:"parts"` // estimated split of the context
	Tools    []InvTool  `json:"tools"`
	Skills   []InvSkill `json:"skills"`
	MCP      []InvMCP   `json:"mcp"`
	Compacts int        `json:"compacts"` // compaction point, 0 = off
	Agent    bool       `json:"agent"`    // an ACP/exec agent: it brings its own prompt and tools
}

type InvPart struct {
	Name   string `json:"name"`
	Tokens int    `json:"tokens"`
}

type InvTool struct {
	Name, Source, Tier, Desc string
	Tokens                   int
}

type InvSkill struct{ Name, Desc string }

type InvMCP struct {
	Name, Status string
	Tools        int
	Tokens       int // estimated tokens its tools add to each request, as sent
}

func est(s string) int { return (len(s) + 3) / 4 }

func queryInventory(s *Server, ctx context.Context, session, _ string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", fmt.Errorf("engine not ready")
	}
	inv := Inventory{Window: s.contextWindow(session)}
	p, _ := e.ProviderFor(session)
	inv.Model = p.label()
	if at := compactAt(p); at > 0 && len(p.ACP) == 0 {
		inv.Compacts = at
	}
	if ss := s.lookup(session); session != "" && ss != nil {
		ss.mu.Lock()
		if u := ss.usage; u != nil {
			inv.Used = int(u.ContextTokens) // 0 = not reported
		}
		ss.mu.Unlock()
	}
	tk, plan := e.sentTools(session)
	for _, t := range tk.Tools() {
		tier := ""
		if plan != nil {
			tier = string(plan[t.Name])
		}
		desc, _, _ := strings.Cut(strings.TrimSpace(t.Description), "\n")
		inv.Tools = append(inv.Tools, InvTool{Name: t.Name, Source: string(t.Source), Tier: tier, Desc: desc, Tokens: toolTokens(t, "")})
	}
	sort.Slice(inv.Tools, func(i, j int) bool { return inv.Tools[i].Name < inv.Tools[j].Name })
	for _, sk := range e.skills.all() {
		inv.Skills = append(inv.Skills, InvSkill{Name: sk.Name, Desc: oneLine(sk.Description, 200)})
	}
	status := e.MCPStatus()
	servers := make([]string, 0, len(status))
	for name := range status {
		servers = append(servers, name)
	}
	perServer := map[string][2]int{} // server -> tools, tokens sent
	for _, t := range tk.Tools() {
		if s := mcpServerOf(t, servers); s != "" {
			n := perServer[s]
			n[0]++
			n[1] += toolTokens(t, tierOf(plan, t.Name))
			perServer[s] = n
		}
	}
	for name, st := range status {
		inv.MCP = append(inv.MCP, InvMCP{Name: name, Status: fmt.Sprint(st), Tools: perServer[name][0], Tokens: perServer[name][1]})
	}
	sort.Slice(inv.MCP, func(i, j int) bool { return inv.MCP[i].Name < inv.MCP[j].Name })
	inv.Agent = len(p.ACP) > 0 || len(p.Exec) > 0
	inv.Parts = e.contextParts(session, inv.Used)
	if inv.Agent {

		inv.Parts = nil
	}
	b, err := json.Marshal(inv)
	return string(b), err
}

// sentTools is the toolkit a session's requests are built from, and its tier
// plan (nil = every tool sent in full): the freehand harness's toolkit, Code
// Mode's REPL and Poll, or the engine's toolkit for the standard loop.
func (e *Toolnexus) sentTools(session string) (*tn.Toolkit, map[string]tn.ToolTier) {
	e.cmu.Lock()
	sc := e.clients[session]
	e.cmu.Unlock()
	switch {
	case sc != nil && sc.code:
		return e.cmToolkit(e.cmFor(session)), nil
	case sc != nil && sc.fh != nil:
		if tk := sc.fh.sent(); tk != nil {
			return tk, e.ToolPlan(session)
		}
		return sc.fh.Tools(e.tk.Load()), nil // no turn yet: what the first one gets
	}
	return e.tk.Load(), e.ToolPlan(session)
}

func tierOf(plan map[string]tn.ToolTier, name string) tn.ToolTier {
	if plan == nil {
		return tn.TierCore
	}
	return plan[name]
}

// toolTokens estimates what t adds to a request at its tier: the full
// schema when core (or untiered), a line of the tool_search index when
// listed, its name when deferred.
func toolTokens(t tn.Tool, tier tn.ToolTier) int {
	switch tier {
	case tn.TierListed:
		desc, _, _ := strings.Cut(strings.TrimSpace(t.Description), "\n")
		return est("- " + t.Name + " — " + oneLine(desc, 120))
	case tn.TierDeferred:
		return est(t.Name + ", ")
	}
	schema, _ := json.Marshal(t.InputSchema)
	return est(t.Name + t.Description + string(schema))
}

// mcpServerOf names the MCP server an MCP tool came from: its name is the
// sanitized server name, "_", then the tool's. The longest match wins.
func mcpServerOf(t tn.Tool, servers []string) string {
	if t.Source != tn.SourceMCP {
		return ""
	}
	best := ""
	for _, s := range servers {
		if strings.HasPrefix(t.Name, tn.Sanitize(s)+"_") && len(s) > len(best) {
			best = s
		}
	}
	return best
}

// contextParts is the estimated split of what a session's next request
// carries, largest causes named: the prompt with each rules file in it on a
// line of its own, the tools as the harness sends them (built-in, the
// tool_search index, then each MCP server), the skills list (not in a
// freehand prompt), and the rest of used (the messages, and the gap between
// the estimates and the provider's count). Estimates are
// characters / 4; used is the provider's count (0 = no turn yet).
func (e *Toolnexus) contextParts(session string, used int) []InvPart {
	e.cmu.Lock()
	sc := e.clients[session]
	e.cmu.Unlock()
	freehand := sc != nil && sc.fh != nil
	prompt := e.pinnedPrompt(session)
	if freehand {
		prompt = e.freehandSystem(session).System
	}
	var parts []InvPart
	sys := est(prompt)
	var rules []InvPart
	for _, r := range e.ruleFiles {
		body := r.Content
		if len(body) > loader.MaxRuleBytes {
			body = body[:loader.MaxRuleBytes]
		}
		head := body
		if len(head) > 200 {
			head = head[:200]
		}
		if strings.TrimSpace(head) == "" || !strings.Contains(prompt, strings.TrimSpace(head)) {
			continue // replaced (--system-prompt) or left out (bare)
		}
		n := est(body)
		sys -= n
		rules = append(rules, InvPart{"rules " + tildePath(r.Path), n})
	}
	parts = append(parts, InvPart{"system prompt", max(sys, 0)})
	parts = append(parts, rules...)

	tk, plan := e.sentTools(session)
	status := e.MCPStatus()
	servers := make([]string, 0, len(status))
	for name := range status {
		servers = append(servers, name)
	}
	builtin, index := 0, 0
	perServer := map[string]int{}
	for _, t := range tk.Tools() {
		tier := tierOf(plan, t.Name)
		n := toolTokens(t, tier)
		switch s := mcpServerOf(t, servers); {
		case s != "":
			perServer[s] += n
		case tier == tn.TierListed || tier == tn.TierDeferred:
			index += n
		default:
			builtin += n
		}
	}
	if plan != nil {
		index += 150 // the tool_search and call_tool definitions
	}
	parts = append(parts, InvPart{"tools", builtin})
	if index > 0 {
		parts = append(parts, InvPart{"tool_search index", index})
	}
	sort.Strings(servers)
	for _, s := range servers {
		if perServer[s] > 0 {
			parts = append(parts, InvPart{"mcp " + s, perServer[s]})
		}
	}
	if !freehand && (sc == nil || !sc.code) {
		if sp := est(e.skills.prompt()); sp > 0 {
			parts = append(parts, InvPart{"skills list", sp})
		}
	}
	if used > 0 {
		known := 0
		for _, p := range parts {
			known += p.Tokens
		}
		if rest := used - known; rest > 0 { // the messages, and what characters / 4 undercounts
			parts = append(parts, InvPart{"messages + estimate gap", rest})
		}
	}
	return parts
}

// ContextParts is contextParts for the usage frame.
func (e *Toolnexus) ContextParts(session string, used int) []wire.UsagePart {
	var out []wire.UsagePart
	for _, p := range e.contextParts(session, used) {
		out = append(out, wire.UsagePart{Name: p.Name, Tokens: p.Tokens})
	}
	return out
}

// tildePath shows a path under the home folder as ~/...
func tildePath(p string) string {
	if h := homeDir(); h != "" && strings.HasPrefix(p, h+string(filepath.Separator)) {
		return "~" + p[len(h):]
	}
	return p
}
