package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/extensions"
)

// ---- sub-agent types -------------------------------------------------------

// maxObservers caps how many observers one agent definition may auto-arm.
const maxObservers = 4

// subagentType is one kind of sub-agent the task tool can start.
type subagentType struct {
	Name, Does, Soul string
	Tools            []tn.Tool
	// Model is a "provider/model" to run on instead of the turn's model
	// ("" = the turn's model). Effort is an optional thinking/effort level.
	Model  string
	Effort string
	// MaxTurns is how many rounds it may work before it must report (0 = the
	// default, see childMaxTurns).
	MaxTurns int
	// Observer fields (Phase 3.5): auto-armed read-only background watchers.
	Observers        []string // up to maxObservers (4) observer agent names
	ObserverMessage  string   // extra local guidance appended to every digest
	ObserveSubagents *bool    // default true when nil: fan out to descendants
}

func (t subagentType) fanOutObservers() bool {
	if t.ObserveSubagents == nil {
		return true
	}
	return *t.ObserveSubagents
}

const exploreSoul = `You are a Karya explore sub-agent: read-only. Find what the main agent asked for by searching and reading; never change anything.
Reply with a concise report: the answer, the exact paths and line numbers that show it, and what you could not find.`

// agentDirs are where agent definitions live: extensions first, then the
// user, then the folder (a later definition with the same name wins).
func agentDirs(root string) []string {
	var dirs []string
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	ext := extensions.Paths(home, root, "agents")
	for i := len(ext) - 1; i >= 0; i-- {
		dirs = append(dirs, ext[i])
	}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".karya", "agents"))
	}
	return append(dirs, filepath.Join(root, ".karya", "agents"))
}

// subagentTypes is general + explore + every *.md agent definition:
//
//	---
//	name: reviewer
//	description: Reviews a diff for bugs   (what the main agent sees)
//	tools: read, grep, glob                (optional; default all)
//	model: myprovider/strong-model        (optional; default the turn's model)
//	max_turns: 20                         (optional; rounds before it must report)
//	---
//	instructions (the sub-agent's system prompt)
func subagentTypes(all []tn.Tool, dirs []string) []subagentType {
	var ro []tn.Tool
	for _, t := range all {
		if t.Hints != nil && t.Hints.ReadOnly {
			ro = append(ro, t)
		}
	}
	m := map[string]subagentType{
		"general":   {Name: "general", Does: "any self-contained sub-task, with all tools", Soul: subagentSoul, Tools: all},
		"explore":   {Name: "explore", Does: "read-only search and investigation; changes nothing", Soul: exploreSoul, Tools: ro},
		advisorName: {Name: advisorName, Does: advisorDoes, Soul: advisorSoul, Tools: ro, Model: os.Getenv("KARYA_ADVISOR_MODEL")},
	}
	for _, d := range dirs {
		files, _ := filepath.Glob(filepath.Join(d, "*.md"))
		for _, f := range files {
			ty, ok := parseAgentFile(f, all)
			if ok {
				if ty.Name == advisorName && ty.Model == "" {
					ty.Model = m[advisorName].Model // own instructions, configured model
				}
				m[ty.Name] = ty
			}
		}
	}
	out := make([]subagentType, 0, len(m))
	for _, ty := range m {
		out = append(out, ty)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func parseAgentFile(path string, all []tn.Tool) (subagentType, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return subagentType{}, false
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	ty := subagentType{Name: strings.TrimSuffix(filepath.Base(path), ".md"), Tools: all}
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		if fm, body, ok := strings.Cut(rest, "\n---"); ok {
			s = strings.TrimPrefix(body, "\n")
			for _, line := range strings.Split(fm, "\n") {
				k, v, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				v = strings.Trim(strings.TrimSpace(v), `"'`)
				switch strings.TrimSpace(k) {
				case "name":
					if v != "" {
						ty.Name = v
					}
				case "description":
					ty.Does = v
				case "model":
					ty.Model = v
				case "effort", "thinking":
					ty.Effort = v
				case "max_turns", "maxTurns":
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						ty.MaxTurns = n
					}
				case "observer":
					seen := map[string]bool{}
					for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '[' || r == ']' }) {
						n = strings.TrimSpace(n)
						if n == "" || seen[n] {
							continue
						}
						seen[n] = true
						ty.Observers = append(ty.Observers, n)
						if len(ty.Observers) >= maxObservers {
							break
						}
					}
				case "observerMessage":
					ty.ObserverMessage = v
				case "observeSubagents":
					b := !strings.EqualFold(v, "false") && v != "0" && !strings.EqualFold(v, "no")
					ty.ObserveSubagents = &b
				case "tools":
					want := map[string]bool{}
					for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '[' || r == ']' }) {
						want[strings.ToLower(n)] = true
					}
					if len(want) > 0 {
						var ts []tn.Tool
						for _, t := range all {
							if want[strings.ToLower(t.Name)] {
								ts = append(ts, t)
							}
						}
						ty.Tools = ts
					}
				}
			}
		}
	}
	ty.Soul = strings.TrimSpace(s)
	if ty.Soul == "" || ty.Name == "general" {
		return subagentType{}, false
	}
	if ty.Does == "" {
		ty.Does = "custom sub-agent " + ty.Name
	}
	return ty, true
}

// ---- background task stop --------------------------------------------------

type bgTask struct {
	cancel  context.CancelFunc
	prompt  string
	session string
}

// bgTasks are the running background sub-agents by id (bg-N).
var bgTasks sync.Map

func taskStopTool() tn.Tool {
	return tn.Tool{
		Name:        "task_stop",
		Description: "Stop a running background sub-agent by its id (bg-N), or list the running ones when id is empty.",
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string", "description": "The background task id, e.g. bg-3"},
		}},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			id, _ := args["id"].(string)
			if id == "" {
				var rows []string
				bgTasks.Range(func(k, v any) bool {
					rows = append(rows, fmt.Sprintf("%s: %s", k, clip(v.(bgTask).prompt, 120)))
					return true
				})
				sort.Strings(rows)
				if len(rows) == 0 {
					return tn.ToolResult{Output: "No background tasks are running."}, nil
				}
				return tn.ToolResult{Output: strings.Join(rows, "\n")}, nil
			}
			v, ok := bgTasks.Load(id)
			if !ok {
				return tn.ToolResult{IsError: true, Output: "No running background task " + id + " (it may have finished already)."}, nil
			}
			v.(bgTask).cancel()
			return tn.ToolResult{Output: "Stopping " + id + "; its report will say it was stopped."}, nil
		},
	}
}

// ---- MCP resources ---------------------------------------------------------

// mcpResourceTools list and read resources across every connected MCP server
// (each server is its own source, so the per-source tools are dispatched).
func (e *Toolnexus) mcpResourceTools() []tn.Tool {
	sources := func(server string) []*tn.McpSource {
		e.mu.Lock()
		defer e.mu.Unlock()
		var out []*tn.McpSource
		names := make([]string, 0, len(e.mcp))
		for n := range e.mcp {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if server == "" || server == n {
				out = append(out, e.mcp[n])
			}
		}
		return out
	}
	call := func(idx int) func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
		return func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			server, _ := args["server"].(string)
			srcs := sources(server)
			if len(srcs) == 0 {
				return tn.ToolResult{IsError: true, Output: "No connected MCP server" + map[bool]string{true: "s", false: " " + server}[server == ""]}, nil
			}
			var outs []string
			for _, s := range srcs {
				r, err := s.ResourceTools()[idx].Execute(args, tc)
				if err != nil {
					return tn.ToolResult{}, err
				}
				if idx == 1 || len(srcs) == 1 {
					return r, nil
				}
				if !r.IsError {
					outs = append(outs, r.Output)
				}
			}
			return tn.ToolResult{Output: strings.Join(outs, "\n")}, nil
		}
	}
	base := (*tn.McpSource)(nil).ResourceTools()
	list, read := base[0], base[1]
	list.Execute, read.Execute = call(0), call(1)
	return []tn.Tool{list, read}
}

// ---- todo reminder ---------------------------------------------------------

// todoNudgeEvery is how many tool calls may pass without a todowrite while
// the list still has open items before a reminder rides on a tool result.
const todoNudgeEvery = 10

type todoState struct {
	open  bool // the last list had items not done
	since int  // tool calls since the last todowrite
}

type todoNudger struct {
	mu sync.Mutex
	m  map[string]*todoState
}

// after sees each finished tool call and returns text to append to its
// result, or "".
func (n *todoNudger) after(session string, ev tn.AfterToolEvent) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.m == nil {
		n.m = map[string]*todoState{}
	}
	st := n.m[session]
	if st == nil {
		st = &todoState{}
		n.m[session] = st
	}
	if ev.Name == "todowrite" {
		st.since, st.open = 0, todosOpen(ev.Args)
		return ""
	}
	if !st.open {
		return ""
	}
	st.since++
	if st.since%todoNudgeEvery != 0 {
		return ""
	}
	return "\n\n[karya reminder] The todo list has not been updated for a while. If work has moved on, update it with todowrite (mark finished items done, add new ones); if it is still accurate, carry on. Do not mention this reminder to the user."
}

// todoFinalNudge goes in when the model ends its turn with open todos.
const todoFinalNudge = "[karya reminder] You are ending your turn while the todo list still has open items. If they are done, mark them done with todowrite; if work remains, continue it; if you are stopping on purpose (blocked, or waiting for the user), say why in one line. Do not mention this reminder to the user."

// open reports whether session's last todo list has items not done.
func (n *todoNudger) open(session string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := n.m[session]
	return st != nil && st.open
}

func todosOpen(args map[string]any) bool {
	items, _ := args["todos"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if done, _ := m["completed"].(bool); !done {
			return true
		}
	}
	return false
}
