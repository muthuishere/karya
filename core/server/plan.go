package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/osfile"
)

func init() {
	queries["plan"] = queryPlan
}

type planSession struct {
	active      bool
	prevModel   string // execution model saved on entry, restored on exit
	planModel   string // resolved planning model (empty if staying on current model)
	planFile    string // last plan/spec file written during Plan Mode
	planTitle   string // last write_plan title
	planSummary string // last write_plan one-sentence summary
}

type planState struct {
	mu   sync.Mutex
	sess map[string]*planSession
}

// InPlanMode reports whether session is currently in Plan Mode.
func (e *Toolnexus) InPlanMode(session string) bool {
	e.plan.mu.Lock()
	defer e.plan.mu.Unlock()
	if ps := e.plan.sess[session]; ps != nil && ps.active {
		return true
	}
	if session != "" {
		if ps := e.plan.sess[""]; ps != nil && ps.active {
			return true
		}
	}
	return false
}

func (e *Toolnexus) planThinking() string {
	if reg := e.Registry(); reg != nil && strings.TrimSpace(reg.PlanThinking) != "" {
		return strings.TrimSpace(reg.PlanThinking)
	}
	return strings.TrimSpace(os.Getenv("KARYA_PLAN_THINKING"))
}

func (e *Toolnexus) configuredPlanModel() string {
	if reg := e.Registry(); reg != nil && strings.TrimSpace(reg.PlanModel) != "" {
		return strings.TrimSpace(reg.PlanModel)
	}
	return strings.TrimSpace(os.Getenv("KARYA_PLAN_MODEL"))
}

func (e *Toolnexus) defaultPlanFile(session string) string {
	name := session
	if name == "" {
		name = "plan"
	}
	return filepath.ToSlash(filepath.Join(".karya", "plans", name+".md"))
}

func (e *Toolnexus) recordPlanFile(session, rel string) {
	e.plan.mu.Lock()
	defer e.plan.mu.Unlock()
	if e.plan.sess == nil {
		e.plan.sess = map[string]*planSession{}
	}
	ps := e.plan.sess[session]
	if ps == nil {
		ps = &planSession{active: true}
		e.plan.sess[session] = ps
	}
	ps.planFile = rel
}

// EnterPlanMode puts session into read-only Plan Mode, optionally swapping to
// an explicit provider/model ref (or configured planModel / KARYA_PLAN_MODEL).
// An invalid explicit ref returns an error and leaves mode and model unchanged.
func (e *Toolnexus) EnterPlanMode(session, explicitRef string) (string, error) {
	explicitRef = strings.TrimSpace(explicitRef)
	reg := e.Registry()

	var targetRef string
	if explicitRef != "" {
		if reg == nil {
			return "", fmt.Errorf("no provider config: cannot resolve plan model %q", explicitRef)
		}
		res, err := reg.Resolve(explicitRef)
		if err != nil {
			return "", fmt.Errorf("invalid plan model %q: %w", explicitRef, err)
		}
		targetRef = res.Ref()
	} else if cfgRef := e.configuredPlanModel(); cfgRef != "" && reg != nil {
		res, err := reg.Resolve(cfgRef)
		if err != nil {
			return "", fmt.Errorf("invalid configured planModel %q: %w", cfgRef, err)
		}
		targetRef = res.Ref()
	}

	curModel := e.ModelFor(session)

	e.plan.mu.Lock()
	if e.plan.sess == nil {
		e.plan.sess = map[string]*planSession{}
	}
	ps := e.plan.sess[session]
	if ps == nil {
		ps = &planSession{}
		e.plan.sess[session] = ps
	}
	// Preserve the original execution model if re-entering /plan with another model.
	if !ps.active && ps.prevModel == "" && targetRef != "" && targetRef != curModel {
		ps.prevModel = curModel
	}
	ps.active = true
	ps.planModel = targetRef
	e.plan.mu.Unlock()

	if targetRef != "" && reg != nil && targetRef != curModel {
		if _, err := e.SetSessionModel(session, targetRef); err != nil {
			// Roll back mode change if model swap failed (e.g. missing key).
			e.plan.mu.Lock()
			ps.active = false
			ps.prevModel = ""
			ps.planModel = ""
			e.plan.mu.Unlock()
			return "", err
		}
	} else {
		// Drop client so planThinking (if configured) takes effect on the next turn.
		e.dropClient(session)
	}

	activeModel := e.ModelFor(session)
	return fmt.Sprintf("plan mode: on (model: %s)\nplan file: %s", activeModel, e.defaultPlanFile(session)), nil
}

// ExitPlanMode leaves Plan Mode, restores the previous execution model (if
// swapped), and queues a handoff reminder when a plan file exists.
func (e *Toolnexus) ExitPlanMode(session string) string {
	e.plan.mu.Lock()
	ps := e.plan.sess[session]
	if ps == nil || !ps.active {
		// Also clear pre-session plan state if session was empty or inherited.
		if pre := e.plan.sess[""]; pre != nil && pre.active {
			ps = pre
		} else {
			e.plan.mu.Unlock()
			return "plan mode: off"
		}
	}
	ps.active = false
	prev := ps.prevModel
	planFile := ps.planFile
	ps.prevModel, ps.planModel, ps.planFile, ps.planTitle, ps.planSummary = "", "", "", "", ""
	e.plan.mu.Unlock()

	restored := ""
	if prev != "" && e.Registry() != nil {
		if _, err := e.SetSessionModel(session, prev); err == nil {
			restored = prev
		}
	} else {
		e.dropClient(session)
	}

	if planFile == "" && e.root != "" {
		cand := e.defaultPlanFile(session)
		if _, err := os.Stat(filepath.Join(e.root, filepath.FromSlash(cand))); err == nil {
			planFile = cand
		}
	}
	if planFile != "" && session != "" {
		e.Remind(session, fmt.Sprintf("Exited Plan Mode. You are now back on the execution model with normal tool permissions. The plan is saved at %s — implement directly from it.", planFile))
	}

	if restored != "" {
		return fmt.Sprintf("plan mode: off (restored %s)", restored)
	}
	return "plan mode: off"
}

// planReminder returns the system reminder injected into turns running in Plan Mode.
func (e *Toolnexus) planReminder(session string) string {
	return fmt.Sprintf(
		"You are in Plan Mode (read-only). Investigate the codebase with read-only tools, resolve ambiguities, write the plan with write_plan (target %s or docs/specs/<name>.md), and call exit_plan_mode when ready for approval. Mutating tools (bash, editing/writing source files outside the plan/spec target, and mutating MCP tools) are blocked until Plan Mode is exited.",
		e.defaultPlanFile(session),
	)
}

// queryPlan implements `/plan [off|exit|status|<provider/model>]`.
func queryPlan(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	arg = strings.TrimSpace(arg)
	switch strings.ToLower(arg) {
	case "status":
		if e.InPlanMode(session) {
			return fmt.Sprintf("plan mode: on (model: %s)\nplan file: %s", e.ModelFor(session), e.defaultPlanFile(session)), nil
		}
		return "plan mode: off", nil
	case "off", "exit":
		return e.ExitPlanMode(session), nil
	case "", "on":
		return e.EnterPlanMode(session, "")
	default:
		return e.EnterPlanMode(session, arg)
	}
}

// planAllowedReadOnly names built-in/host read-only tools that are always safe
// in Plan Mode even when invoked without ToolHints.
var planAllowedReadOnly = map[string]bool{
	"read":         true,
	"glob":         true,
	"grep":         true,
	"ls":           true,
	"list_dir":     true,
	"web_search":   true,
	"web_fetch":    true,
	"tool_search":  true,
	"skill_search": true,
	"skill":        true,
	"agents_list":  true,
	"memory_read":  true,
	"lsp":          true,
	"task":         true, // subagents inherit ModePlan and its read-only gate
}

// planGate enforces read-only Plan Mode on the server:
//   - read-only tools (by Hints.ReadOnly or planAllowedReadOnly) are allowed;
//   - write/edit are allowed only for .karya/plans/<session>.md or docs/specs/*.md;
//   - everything else is blocked with a clear error.
func (e *Toolnexus) planGate(session string) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	return func(_ context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		name := ev.Name
		args := ev.Args
		hints := ev.Hints
		// Unwrap call_tool so deferred mutating tools cannot bypass Plan Mode.
		if name == "call_tool" {
			if inner, _ := args["name"].(string); inner != "" {
				name = inner
				if innerArgs, _ := args["arguments"].(map[string]any); innerArgs != nil {
					args = innerArgs
				} else {
					args = nil
				}
				hints = nil
				if tk := e.tk.Load(); tk != nil {
					if t, ok := tk.Get(name); ok {
						hints = t.Hints
					}
				}
			}
		}
		if (hints != nil && hints.ReadOnly) || planAllowedReadOnly[name] {
			return nil, nil
		}
		if name == "write_plan" || name == "exit_plan_mode" {
			return nil, nil
		}
		if name == "write" || name == "edit" {
			if rel, ok := e.planTargetPath(session, toolPathArg(args)); ok {
				e.recordPlanFile(session, rel)
				return nil, nil
			}
		}
		return &tn.ToolOverride{Result: &tn.ToolResult{
			IsError: true,
			Output:  fmt.Sprintf("blocked in plan mode; exit plan mode to make changes (%s)", name),
		}}, nil
	}
}

func toolPathArg(args map[string]any) string {
	for _, k := range []string{"path", "file_path", "filePath", "filepath"} {
		if s, ok := args[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// planTargetPath checks whether p resolves to .karya/plans/<session>.md or
// docs/specs/*.md inside the workspace root, returning the slash-normalized
// relative path when allowed.
func (e *Toolnexus) planTargetPath(session, p string) (string, bool) {
	if p == "" {
		return "", false
	}
	var rel string
	if e.root != "" {
		rootAbs, err := filepath.Abs(e.root)
		if err != nil {
			return "", false
		}
		target := p
		if !filepath.IsAbs(target) {
			target = filepath.Join(rootAbs, target)
		}
		targetAbs, err := filepath.Abs(target)
		if err != nil {
			return "", false
		}
		r, err := filepath.Rel(rootAbs, targetAbs)
		if err != nil {
			return "", false
		}
		rel = filepath.ToSlash(filepath.Clean(r))
	} else {
		if filepath.IsAbs(p) {
			return "", false
		}
		rel = filepath.ToSlash(filepath.Clean(p))
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	// 1. .karya/plans/<session>.md (or .karya/plans/<name>.md when session is empty)
	if session != "" {
		if rel == ".karya/plans/"+session+".md" {
			return rel, true
		}
	} else if rest, ok := strings.CutPrefix(rel, ".karya/plans/"); ok && strings.HasSuffix(rest, ".md") && !strings.Contains(rest, "/") && rest != ".md" {
		return rel, true
	}
	// 2. docs/specs/*.md (single level, no traversal)
	if rest, ok := strings.CutPrefix(rel, "docs/specs/"); ok && strings.HasSuffix(rest, ".md") && !strings.Contains(rest, "/") && rest != ".md" {
		return rel, true
	}
	return "", false
}

// planTools returns the Plan Mode host tools (write_plan and exit_plan_mode).
// Both tools enforce that the session is currently in Plan Mode.
func (e *Toolnexus) planTools() []tn.Tool {
	return []tn.Tool{
		e.writePlanTool(),
		e.exitPlanModeTool(),
	}
}

func (e *Toolnexus) writePlanTool() tn.Tool {
	return tn.Tool{
		Name:        "write_plan",
		Description: "Write or replace the session's Markdown plan in Plan Mode (.karya/plans/<session>.md or docs/specs/<name>.md). Only available while in Plan Mode.",
		InputSchema: tn.JSONSchema{
			"type":     "object",
			"required": []string{"title", "summary", "markdown"},
			"properties": map[string]any{
				"title":    map[string]any{"type": "string", "description": "Short title for the plan."},
				"summary":  map[string]any{"type": "string", "description": "One-sentence summary of the plan."},
				"markdown": map[string]any{"type": "string", "description": "Full Markdown body of the plan."},
				"path":     map[string]any{"type": "string", "description": "Optional target path (.karya/plans/<session>.md or docs/specs/<name>.md)."},
			},
		},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			_, session, _, _ := turnContextInfo(tc)
			if !e.InPlanMode(session) {
				return tn.ToolResult{IsError: true, Output: "write_plan is only available in Plan Mode (/plan)"}, nil
			}
			title, _ := args["title"].(string)
			summary, _ := args["summary"].(string)
			markdown, _ := args["markdown"].(string)
			target, _ := args["path"].(string)
			title = strings.TrimSpace(title)
			summary = strings.TrimSpace(summary)
			markdown = strings.TrimSpace(markdown)
			if title == "" || summary == "" || markdown == "" {
				return tn.ToolResult{IsError: true, Output: "write_plan requires title, summary, and markdown"}, nil
			}
			if strings.TrimSpace(target) == "" {
				target = e.defaultPlanFile(session)
			}
			rel, ok := e.planTargetPath(session, target)
			if !ok {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("write_plan path %q is outside allowed plan targets (.karya/plans/%s.md or docs/specs/*.md)", target, session)}, nil
			}
			absPath := filepath.FromSlash(rel)
			if e.root != "" {
				absPath = filepath.Join(e.root, absPath)
			}
			if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("write_plan mkdir: %v", err)}, nil
			}
			content := fmt.Sprintf("# %s\n\n> %s\n\n%s\n", title, summary, markdown)
			tmp := absPath + ".tmp"
			if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("write_plan write: %v", err)}, nil
			}
			if err := osfile.Rename(tmp, absPath); err != nil {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("write_plan rename: %v", err)}, nil
			}
			e.plan.mu.Lock()
			if e.plan.sess == nil {
				e.plan.sess = map[string]*planSession{}
			}
			ps := e.plan.sess[session]
			if ps == nil {
				ps = &planSession{active: true}
				e.plan.sess[session] = ps
			}
			ps.planFile = rel
			ps.planTitle = title
			ps.planSummary = summary
			e.plan.mu.Unlock()
			return tn.ToolResult{Output: fmt.Sprintf("plan written: %s (%d bytes)", rel, len(content))}, nil
		},
	}
}

func (e *Toolnexus) exitPlanModeTool() tn.Tool {
	return tn.Tool{
		Name:        "exit_plan_mode",
		Description: "Signal that the plan is ready for approval and handoff back to the execution model. Only available while in Plan Mode.",
		InputSchema: tn.JSONSchema{
			"type": "object",
			"properties": map[string]any{
				"summary": map[string]any{"type": "string", "description": "Optional summary of the plan for the approval prompt."},
			},
		},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ti, session, _, callID := turnContextInfo(tc)
			if !e.InPlanMode(session) {
				return tn.ToolResult{IsError: true, Output: "exit_plan_mode is only available in Plan Mode"}, nil
			}
			e.plan.mu.Lock()
			ps := e.plan.sess[session]
			if ps == nil {
				ps = e.plan.sess[""]
			}
			var planFile, title, summary string
			if ps != nil {
				planFile = ps.planFile
				title = ps.planTitle
				summary = ps.planSummary
			}
			e.plan.mu.Unlock()

			if s, _ := args["summary"].(string); strings.TrimSpace(s) != "" {
				summary = strings.TrimSpace(s)
			}
			if planFile == "" {
				cand := e.defaultPlanFile(session)
				abs := filepath.FromSlash(cand)
				if e.root != "" {
					abs = filepath.Join(e.root, abs)
				}
				if _, err := os.Stat(abs); err == nil {
					planFile = cand
				}
			}

			// Headless mode (no interactive ask bridge): do not block, report plan ready.
			if ti == nil || ti.h.WaitFor == nil {
				if planFile != "" {
					return tn.ToolResult{Output: fmt.Sprintf("plan ready (headless): %s", planFile)}, nil
				}
				return tn.ToolResult{Output: "plan ready (headless)"}, nil
			}

			prompt := "Approve plan and switch to execution model?"
			if title != "" {
				prompt = fmt.Sprintf("Approve plan %q", title)
				if summary != "" {
					prompt += " — " + summary
				}
				if planFile != "" {
					prompt += fmt.Sprintf(" (%s)", planFile)
				}
				prompt += " and switch to execution model?"
			} else if summary != "" {
				prompt = fmt.Sprintf("Approve plan: %s (%s)?", summary, planFile)
			}

			ans, err := ti.h.WaitFor(tn.Request{
				ID:     "plan-exit-" + callID,
				Kind:   "permission",
				Prompt: prompt,
				Data: map[string]any{
					"tool":      "exit_plan_mode",
					"plan_file": planFile,
					"title":     title,
					"summary":   summary,
				},
			})
			if err != nil {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("exit_plan_mode approval failed: %v", err)}, nil
			}
			if !ans.Ok {
				return tn.ToolResult{Output: "plan not approved; remaining in plan mode." + userSaid(ans)}, nil
			}
			msg := e.ExitPlanMode(session)
			return tn.ToolResult{Output: "plan approved; " + msg}, nil
		},
	}
}
