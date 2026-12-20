package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// promptSkills is how many skills the system prompt names. Listing every
// installed skill (often 100+) costs thousands of tokens on every turn; the
// rest are a skill_search away.
const promptSkills = 5

// skillCatalog owns the skills instead of toolnexus, whose catalog would put
// every skill in the system prompt. The prompt names only the skills used
// most in this folder (.karya/tool-usage.json, keys "skill:<name>"); the
// skill tool still loads any installed skill, and each load counts toward
// next time's list.
type skillCatalog struct {
	src    *tn.SkillSource // nil: no skill dirs
	usage  *toolUsage
	pinned []string // always listed in the prompt (skills.json "pinned")
}

func loadSkillCatalog(dirs []string, usage *toolUsage, pinned []string) *skillCatalog {
	c := &skillCatalog{usage: usage, pinned: append(builtinNames(), pinned...)}
	c.src = tn.LoadSkillsWith(tn.LoadSkillsOptions{Dirs: dirs, Skills: builtinSkills()})
	return c
}

func (c *skillCatalog) has(name string) bool {
	if c == nil || c.src == nil {
		return false
	}
	_, ok := c.src.Skills[name]
	return ok
}

// all returns every skill, by name.
func (c *skillCatalog) all() []tn.SkillInfo {
	if c == nil || c.src == nil {
		return nil
	}
	out := make([]tn.SkillInfo, 0, len(c.src.Skills))
	for _, s := range c.src.Skills {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// readPinnedSkills reads "pinned" from ~/.karya/skills.json and
// <root>/.karya/skills.json, user first, each name once:
//
//	{ "pinned": ["aos"] }
func readPinnedSkills(home, root string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range []string{filepath.Join(home, ".karya", "skills.json"), filepath.Join(root, ".karya", "skills.json")} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var cfg struct {
			Pinned []string `json:"pinned"`
		}
		if json.Unmarshal(b, &cfg) != nil {
			continue
		}
		for _, n := range cfg.Pinned {
			if n != "" && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// listed is what the prompt names: every installed pinned skill, then the
// most-loaded others, up to promptSkills more.
func (c *skillCatalog) listed() []tn.SkillInfo {
	var out []tn.SkillInfo
	pin := map[string]bool{}
	for _, n := range c.pinned {
		if s, ok := c.src.Skills[n]; ok {
			out = append(out, s)
			pin[n] = true
		}
	}
	for _, s := range c.top(promptSkills + len(pin)) {
		if len(out) >= len(pin)+promptSkills {
			break
		}
		if !pin[s.Name] {
			out = append(out, s)
		}
	}
	return out
}

// top returns up to n skills that have been loaded here, most loads first.
func (c *skillCatalog) top(n int) []tn.SkillInfo {
	var used []tn.SkillInfo
	for _, s := range c.all() {
		if c.usage != nil && c.usage.get("skill:"+s.Name) > 0 {
			used = append(used, s)
		}
	}
	sort.SliceStable(used, func(i, j int) bool {
		return c.usage.get("skill:"+used[i].Name) > c.usage.get("skill:"+used[j].Name)
	})
	if len(used) > n {
		used = used[:n]
	}
	return used
}

// prompt is the system-prompt section. It is built once per server start,
// so the cached prompt prefix stays the same for the whole run.
func (c *skillCatalog) prompt() string {
	all := c.all()
	if len(all) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n<skills>\n%d skills (packaged instructions for specific tasks) are installed. Before a task that a specialised workflow or CLI might cover, look for one with skill_search.\n", len(all))
	if top := c.listed(); len(top) > 0 {
		b.WriteString("Ready to load (pinned, then used most here):\n")
		for _, s := range top {
			fmt.Fprintf(&b, "- **%s**: %s\n", s.Name, oneLine(s.Description, 200))
		}
	}
	b.WriteString("</skills>")
	return b.String()
}

// tools are the skill loader (any installed skill) and skill_search.
func (c *skillCatalog) tools() []tn.Tool {
	if c == nil || c.src == nil {
		return nil
	}
	load := c.src.Tool
	inner := load.Execute
	load.Hints = &tn.ToolHints{ReadOnly: true} // reads instructions: no approval, and it may run beside other reads
	load.Description = "Load a skill's instructions by name. The system prompt lists the skills used most here; find any other with skill_search first."
	load.Execute = func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		r, err := inner(args, tc)
		if name, _ := args["name"].(string); err == nil && !r.IsError && c.usage != nil {
			c.usage.inc("skill:" + name)
		}
		return r, err
	}
	search := tn.Tool{
		Name:        "skill_search",
		Description: "Search the installed skills by keywords (name and description). Returns the best matches; load one with the skill tool.",
		Hints:       &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "keywords, e.g. \"screenshot window\" or \"pdf\""},
			},
			"required":             []string{"query"},
			"additionalProperties": false,
		},
		Execute: func(args map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			q, _ := args["query"].(string)
			hits := c.search(q, 8)
			if len(hits) == 0 {
				return tn.ToolResult{Output: fmt.Sprintf("no skill matches %q; try other words", q)}, nil
			}
			var b strings.Builder
			for _, s := range hits {
				fmt.Fprintf(&b, "%s: %s\n", s.Name, oneLine(s.Description, 300))
			}
			return tn.ToolResult{Output: strings.TrimRight(b.String(), "\n")}, nil
		},
	}
	return []tn.Tool{load, search}
}

// search ranks skills by query words found: a name hit counts 3, a
// description hit 1; ties go to the skill used more here.
func (c *skillCatalog) search(q string, n int) []tn.SkillInfo {
	words := strings.Fields(strings.ToLower(q))
	type hit struct {
		s     tn.SkillInfo
		score int
	}
	var hits []hit
	for _, s := range c.all() {
		name, desc := strings.ToLower(s.Name), strings.ToLower(s.Description)
		score := 0
		for _, w := range words {
			if strings.Contains(name, w) {
				score += 3
			} else if strings.Contains(desc, w) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, hit{s, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return c.usage.get("skill:"+hits[i].s.Name) > c.usage.get("skill:"+hits[j].s.Name)
	})
	var out []tn.SkillInfo
	for i := 0; i < len(hits) && i < n; i++ {
		out = append(out, hits[i].s)
	}
	return out
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

// skillHint returns text to append to a failed tool result when the model
// asked for a skill as a tool ("aos", or tool_search "select:aos"), or "".
// Small models do this often; the hint turns a dead end into the next step.
func skillHint(c *skillCatalog, ev tn.AfterToolEvent) string {
	if !ev.Result.IsError {
		return ""
	}
	var asked []string
	out := ev.Result.Output
	switch {
	case strings.HasPrefix(out, "Unknown tool: "):
		asked = []string{strings.TrimSpace(strings.TrimPrefix(out, "Unknown tool: "))}
	case strings.HasPrefix(out, "tool_search: no such tool: "):
		for _, n := range strings.Split(strings.TrimPrefix(out, "tool_search: no such tool: "), ",") {
			asked = append(asked, strings.TrimSpace(n))
		}
	default:
		return ""
	}
	var skills []string
	for _, n := range asked {
		if n != "" && c.has(n) {
			skills = append(skills, n)
		}
	}
	if len(skills) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\n%s is a skill, not a tool. Call skill with {\"name\": %q} to load its instructions, then follow them (usually by running its commands with bash).", strings.Join(skills, ", "), skills[0])
}
