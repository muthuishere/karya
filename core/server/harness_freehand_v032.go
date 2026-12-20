//go:build !tnbridge

package server

// The freehand harness on ToolNexus v0.32.0: bash and history, plus the MCP
// tools the user connected sent as tools. The bridge build (tnbridge,
// harness_freehand_bridge.go) replaces it once ToolNexus ships tn-tool.

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/harness/freehand"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/sysprompt"
)

// buildHarness constructs the tn.Harness for mode, with bash run in dir.
// Standard and codemode return (nil, nil): standard uses Karya's default loop,
// and codemode uses Karya's fast in-process clicodemode engine (no Node/Bun).
// opts.planMode (may be nil) reports whether the running turn is in Plan
// Mode; opts.replacePrompt says the caller's system prompt is already the
// freehand one. The other options are for the bridge build (tnbridge).
func buildHarness(mode, dir string, opts harnessOpts) (tn.Harness, error) {
	switch mode {
	case "", HarnessStandard, HarnessCodeMode:
		return nil, nil
	case HarnessFreehand:
		a, err := freehand.New(freehand.Options{
			Dir:                dir,
			Prompt:             freehandPrompt,
			KeepHostCompaction: true, // a backstop for a model that never prunes
			AcknowledgeTrusted: true,
			Meter:              &freehand.MeterOptions{}, // no price table yet: the line says "cost n/a"
		})
		if err != nil {
			return nil, err
		}
		return &freehandHarness{Adapter: a, planMode: opts.planMode, ownPrompt: opts.replacePrompt}, nil
	default:
		return nil, fmt.Errorf("unknown harness %q", mode)
	}
}

// freehandPrompt is the whole behaviour prompt of a freehand session. It
// names only what the model is given: bash, history, and whatever MCP
// servers the user connected.
const freehandPrompt = `You are Karya, a coding agent working in one project folder through bash: run commands, write scripts, read and edit files with it. Set timeout_seconds for slow commands. Any other tool you are given comes from an MCP server the user connected. Your context is yours to manage: when old tool output is no longer needed, call history with drop=[call ids] to replace those results with stubs. Work until the task is done, then answer briefly.`

// freehandPlanTools are added to a freehand turn in Plan Mode, where bash is
// blocked: the read-only file tools to investigate with, and the plan tools.
var freehandPlanTools = map[string]bool{"read": true, "grep": true, "glob": true, "write_plan": true, "exit_plan_mode": true}

// freehandHarness is ToolNexus's freehand adapter held to what the name
// promises. The adapter hides only ToolNexus's own built-ins; Karya's tools
// (sub-agents, threads, huddle, watches, messaging, memory, skills) are
// custom tools and would all stay, sent in full because freehand has no
// tool tiers. Here the model gets bash and history, plus the MCP tools the
// user connected, which bash cannot reach.
type freehandHarness struct {
	*freehand.Adapter
	planMode  func() bool
	ownPrompt bool

	// The toolkit last built for a run, reused while the base toolkit and
	// Plan Mode stay the same. ToolNexus freezes a tier plan per *Toolkit,
	// so a fresh one each run would rebuild the plan every turn (and keep
	// every old one); /context reads it to report what is sent.
	mu       sync.Mutex
	memoBase *tn.Toolkit
	memoKey  string
	memo     *tn.Toolkit
}

// sent is the toolkit the last run was given (nil before the first run).
func (h *freehandHarness) sent() *tn.Toolkit {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.memo
}

// Tools implements tn.Harness. It is called once per run, so Plan Mode is
// read per turn.
func (h *freehandHarness) Tools(base *tn.Toolkit) *tn.Toolkit {
	plan := h.planMode != nil && h.planMode()
	var key strings.Builder
	fmt.Fprintf(&key, "plan=%v", plan)
	for _, t := range base.Tools() {
		key.WriteString("\x00" + t.Name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.memo != nil && h.memoBase == base && h.memoKey == key.String() {
		return h.memo
	}
	h.memoBase, h.memoKey, h.memo = base, key.String(), h.mapTools(base, plan)
	return h.memo
}

func (h *freehandHarness) mapTools(base *tn.Toolkit, plan bool) *tn.Toolkit {
	all := h.Adapter.Tools(base) // base with freehand's bash in place of the builtin, plus history
	// The two resource tools are Karya's own and always registered: they are
	// kept only when a server is connected.
	resource := func(t tn.Tool) bool { return t.Name == "list_mcp_resources" || t.Name == "read_mcp_resource" }
	servers := false
	for _, t := range all.Tools() {
		servers = servers || (t.Source == tn.SourceMCP && !resource(t))
	}
	return all.MapTools(func(t tn.Tool) (tn.Tool, bool) {
		switch {
		case resource(t):
			return t, servers
		case t.Name == "bash":
			return failOnExit(t), true
		case t.Name == "history", t.Source == tn.SourceMCP:
			return t, true
		case plan && freehandPlanTools[t.Name]:
			return t, true
		}
		return t, false
	})
}

// failOnExit marks a freehand bash result as an error when the command
// exited non-zero, as the standard bash tool does. The adapter reports the
// exit only in the text ("[exit: exit status 3]"), so without this a failed
// command shows as a success and PostToolUseFailure hooks never fire.
func failOnExit(t tn.Tool) tn.Tool {
	run := t.Execute
	t.Execute = func(a map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		res, err := run(a, tc)
		if err == nil && !res.IsError && freehandExit.MatchString(res.Output) {
			res.IsError = true
		}
		return res, err
	}
	return t
}

var freehandExit = regexp.MustCompile(`\n\[exit: [^\]\n]*\]$`)

// Prompt implements tn.Harness. A session's prompt is composed by
// freehandSystem and already complete; anything else (a thread's persona)
// gets the freehand text appended by the adapter.
func (h *freehandHarness) Prompt(base string) string {
	if h.ownPrompt {
		return base
	}
	return h.Adapter.Prompt(base)
}

// freehandSystem is a freehand session's system prompt: the freehand text
// and the user's rules (the part every session shares), then where the
// session runs and where skills and memories are kept on disk, for the model
// to read with bash. None of Karya's tool guide, skills list or memory
// indexes: they describe tools a freehand session does not have. It is
// pinned per session, so the cached prefix holds across turns.
func (e *Toolnexus) freehandSystem(session string) *sessPrompt {
	if v, ok := e.fhsys.Load(session); ok {
		return v.(*sessPrompt)
	}
	// Saved beside the session's standard prompt, so a resume after a server
	// restart sends the same bytes (the environment section changes as the
	// work does).
	snap := promptSnapshotPath(e.root, session+".freehand")
	if raw, err := os.ReadFile(snap); err == nil && snap != "" && !e.pr.opts.NoSnapshot {
		var sp sessPrompt
		if json.Unmarshal(raw, &sp) == nil && sp.V == 1 && sp.Hash == sp.hash() && sp.Static >= 0 && sp.Static <= len(sp.System) {
			sp.Source = "snapshot"
			v, _ := e.fhsys.LoadOrStore(session, &sp)
			return v.(*sessPrompt)
		}
	}
	now := time.Now()
	sp := &sessPrompt{V: 1, Created: now.UTC(), Source: "live"}
	if e.pr.opts.Bare {
		sp.System = joinNonEmpty(freehandPrompt, sysprompt.Bare(e.root, now))
	} else {
		static := freehandPrompt
		if e.pr.opts.Custom != "" { // replaces the rules, as it does in the standard prompt
			static = joinNonEmpty(static, e.pr.opts.Custom)
		} else {
			static = joinNonEmpty(static, e.rules)
		}
		tail := sysprompt.Section{ID: "environment", Scope: sysprompt.Session, Body: loader.Environment(e.root, now)}.Render()
		tail = joinNonEmpty(tail, e.freehandPointers())
		tail = joinNonEmpty(sysprompt.Defang(tail), sysprompt.Section{ID: "append", Scope: sysprompt.Session, Body: e.pr.opts.Append}.Render())
		sp.System, sp.Static = joinNonEmpty(static, tail), len(static)
	}
	sp.Hash = sp.hash()
	if session != "" {
		e.saveSnapshot(session+".freehand", sp)
	}
	v, _ := e.fhsys.LoadOrStore(session, sp)
	return v.(*sessPrompt)
}
