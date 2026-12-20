package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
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
	tk := e.Toolkit()
	plan := e.ToolPlan(session)
	toolTok := 0
	mcpTools := map[string]int{}
	for _, t := range tk.Tools() {
		schema, _ := json.Marshal(t.InputSchema)
		n := est(t.Name + t.Description + string(schema))
		tier := ""
		if plan != nil {
			tier = string(plan[t.Name])
		}
		if tier != string(tn.TierDeferred) {
			toolTok += n
		}
		desc, _, _ := strings.Cut(strings.TrimSpace(t.Description), "\n")
		inv.Tools = append(inv.Tools, InvTool{Name: t.Name, Source: string(t.Source), Tier: tier, Desc: desc, Tokens: n})
		if t.Source == tn.SourceMCP {
			mcpTools[t.Name]++
		}
	}
	sort.Slice(inv.Tools, func(i, j int) bool { return inv.Tools[i].Name < inv.Tools[j].Name })
	sp := e.skills.prompt()
	for _, sk := range e.skills.all() {
		inv.Skills = append(inv.Skills, InvSkill{Name: sk.Name, Desc: oneLine(sk.Description, 200)})
	}
	for name, st := range e.MCPStatus() {
		n := 0
		for tool := range mcpTools {
			if strings.HasPrefix(tool, name) {
				n++
			}
		}
		inv.MCP = append(inv.MCP, InvMCP{Name: name, Status: fmt.Sprint(st), Tools: n})
	}
	sort.Slice(inv.MCP, func(i, j int) bool { return inv.MCP[i].Name < inv.MCP[j].Name })
	inv.Agent = len(p.ACP) > 0 || len(p.Exec) > 0
	sys := est(e.pinnedPrompt(session))
	inv.Parts = []InvPart{{"system prompt", sys}, {"tools", toolTok}, {"skills list", est(sp)}}
	if inv.Used > 0 {
		if rest := inv.Used - sys - toolTok - est(sp); rest > 0 {
			inv.Parts = append(inv.Parts, InvPart{"messages", rest})
		}
	}
	if inv.Agent {
		inv.Parts = nil
	}
	b, err := json.Marshal(inv)
	return string(b), err
}
