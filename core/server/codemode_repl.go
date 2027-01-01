package server

// Code Mode's tool surface and script bridge. A Code Mode session advertises
// exactly two tools, REPL and Poll (its own toolkit, so MCP tools that
// connect later never reach the request). Scripts run in one persistent
// clicodemode session per Karya session. Every Karya tool is an operation
// of that session; its handler runs the tool through the same BeforeTool
// (permission gate, PreToolUse hooks, a command's limits) and AfterTool
// (key redaction, output cap, PostToolUse hooks) as a direct tool call.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	cm "github.com/muthuishere/clicodemode/codemode"
	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/codemode"
)

// Tool names of the Code Mode surface.
const (
	ToolREPL = "REPL"
	ToolPoll = "Poll"
)

// Script run limits. Variables so tests can shorten them.
var (
	cmDetachAfter = 30 * time.Second // a script still running after this returns a handle
	cmRunTimeout  = 10 * time.Minute // default cap for one script, background work included
	cmMaxTimeout  = 60 * time.Minute // the most a script may ask for
	cmPollWait    = 10 * time.Second // Poll's default wait for something new
	cmPollMaxWait = 60 * time.Second // and its longest
	cmSleepMax    = 10 * time.Minute // sleep(ms) ceiling
)

// Failure markers on errors the bridge raises. A script that dies of one of
// these did not fail through the model's fault, so it does not count toward
// the fallback.
const (
	markDenied    = "[denied] "
	markCancelled = "[cancelled] "
	markNetwork   = "[network] "
	markStopped   = "[stopped] "
)

// codeModeFellBack is the hook point for switching model after a Code Mode
// fallback (issue #25). nil = stay on the same model in normal mode.
var codeModeFellBack func(session, ref string)

// ---- the session toolkit ----------------------------------------------------

// toolkit is the two-tool toolkit the session's client is given.
func (e *Toolnexus) cmToolkit(cs *cmSession) *tn.Toolkit {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.tk == nil {
		tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false})
		if err != nil { // no sources at all: cannot fail in practice
			log.Printf("karyad: session %s: code mode toolkit: %v", cs.id, err)
			return e.tk.Load()
		}
		tk.Register(e.replTool(cs), pollTool(cs))
		cs.tk = tk
	}
	return cs.tk
}

func (e *Toolnexus) replTool(cs *cmSession) tn.Tool {
	return tn.Tool{
		Name:        ToolREPL,
		Description: e.replDescription(),
		Source:      tn.SourceBuiltin,
		// The program itself only computes; each tool it calls is gated on its own.
		Hints: &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{
			"type": "object",
			"properties": map[string]any{
				"code":       map[string]any{"type": "string", "description": "The JavaScript program. Top-level await works; the last expression is the result."},
				"dry_run":    map[string]any{"type": "boolean", "description": "Only check the program and list the calls it would make, with their permission verdicts. Nothing runs."},
				"timeout_ms": map[string]any{"type": "integer", "description": "Stop the program (and its background work) after this long. Default 600000."},
			},
			"required": []any{"code"},
		},
		ConcurrencySafe: func(map[string]any) bool { return false },
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ctx := context.Background()
			callID := ""
			if tc != nil {
				if tc.Ctx != nil {
					ctx = tc.Ctx
				}
				callID = tc.CallID
			}
			code, _ := args["code"].(string)
			dry, _ := args["dry_run"].(bool)
			var timeout time.Duration
			if f, ok := args["timeout_ms"].(float64); ok && f > 0 {
				timeout = min(time.Duration(f)*time.Millisecond, cmMaxTimeout)
			}
			return e.runREPL(ctx, cs, callID, code, dry, timeout)
		},
	}
}

func (e *Toolnexus) replDescription() string {
	var names []string
	for _, t := range e.tk.Load().Tools() {
		if t.Source != tn.SourceMCP {
			names = append(names, codemode.Segment(t.Name))
		}
	}
	sort.Strings(names)
	return `Run a JavaScript program in this workspace. In this session this is how every tool is used: tools are async functions the program calls and awaits. Top-level variables and functions stay defined for later REPL calls.

What a program can call:
- tools.<name>(args): Karya's tools, with the same arguments as the tool. Here: ` + strings.Join(names, ", ") + `.
- mcp.<server>.<tool>(args): tools of connected MCP servers (servers that connect later appear too).
- skills.search(args), skills.load(args): find and load skills.
- agent.run(args): start a sub-agent.
- web.fetch(args), web.search(args).
- $` + "`cmd ${value}`" + `: run a shell command and resolve to its output, a string (a command that fails throws); backslashes reach the shell as written; each ${value} becomes one quoted argument (an array: one per item; {raw: "..."} goes in unquoted). It runs until the program's own limit (timeout_ms), so raise that for longer work; tools.bash takes its own timeout and run_in_background.
- describe(name): with no name the namespaces; with "tools" or "mcp.<server>" the ops in it; with an op name its argument schema.
- sleep(ms), console.log(...).
There are no imports, timers, files or network except through these functions.

A failed call throws, so wrap a call in try/catch to carry on. When the user or a hook refuses a call, only that call fails. The program is checked before it runs: a syntax error, an unknown op or a literal argument of the wrong shape stops it with line:col and nothing is called. The result has the last expression's value, console output, and any error. A program still running after a while returns a handle and goes on in the background; collect it with Poll. dry_run: true lists the calls the program would make and whether each would be allowed, asked or refused, without running it.`
}

func pollTool(cs *cmSession) tn.Tool {
	return tn.Tool{
		Name:        ToolPoll,
		Description: "Collect what REPL programs that are still running have produced since the last look: console output, their result or error, in order, and whether they have finished. Use it after a REPL result came back with a handle. Waits up to wait_ms for something new.",
		Source:      tn.SourceBuiltin,
		Hints:       &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{
			"type": "object",
			"properties": map[string]any{
				"handle":  map[string]any{"type": "integer", "description": "One program's handle; omit for all of them."},
				"wait_ms": map[string]any{"type": "integer", "description": "How long to wait for news (default 10000, at most 60000)."},
			},
		},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ctx := context.Background()
			if tc != nil && tc.Ctx != nil {
				ctx = tc.Ctx
			}
			h, _ := args["handle"].(float64)
			wait := cmPollWait
			if f, ok := args["wait_ms"].(float64); ok && f >= 0 {
				wait = min(time.Duration(f)*time.Millisecond, cmPollMaxWait)
			}
			return cs.poll(ctx, int64(h), wait), nil
		},
	}
}

// poll waits until there is news (or the wait ends) and reports it.
func (cs *cmSession) poll(ctx context.Context, handle int64, wait time.Duration) tn.ToolResult {
	cs.mu.Lock()
	s := cs.s
	cs.mu.Unlock()
	if s == nil {
		return tn.ToolResult{Output: `{"events":[],"done":true,"note":"no program has run yet"}`}
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	events, done, err := s.PollWait(wctx, handle)
	if err != nil && ctx.Err() != nil {
		return tn.ToolResult{Output: "poll cancelled", IsError: true}
	}
	if events == nil {
		events = []cm.Event{}
	}
	for i := range events {
		events[i].Text, _ = clipLines(events[i].Text)
	}
	return tn.ToolResult{Output: cmJSON(map[string]any{"events": events, "done": done})}
}

// ---- the script runtime -------------------------------------------------------

// cmEnsure makes the session's script runtime on first use and defines the
// namespaces again whenever the ops changed (a server connected or left).
func (e *Toolnexus) cmEnsure(cs *cmSession) (*cm.Session, *cm.Engine) {
	cs.mu.Lock()
	if cs.s == nil {
		cs.reg = cm.NewRegistry("karya")
		cs.opTool = map[string]string{}
		cs.eng = cm.NewEngine(cs.reg) // zero Exec policy: no programs except through $ and tools
		cs.eng.Policy.Limits.Timeout = cmRunTimeout
		cs.s = cs.eng.NewSession(cm.SessionConfig{DetachAfter: cmDetachAfter, Timeout: cmRunTimeout})
		cs.defRev = 0
		cs.mu.Unlock()
		e.cmRegisterAll(cs)
		cs.mu.Lock()
	}
	s, eng, rev := cs.s, cs.eng, cs.reg.Revision()
	stale := rev != cs.defRev
	cs.defRev = rev
	cs.mu.Unlock()
	if stale {
		for name, v := range codemode.Globals(eng) {
			s.Define(name, v)
		}
	}
	return s, eng
}

// cmRegisterAll registers every Karya tool, the namespace aliases, the
// connected MCP servers' tools and the helpers.
func (e *Toolnexus) cmRegisterAll(cs *cmSession) {
	tk := e.tk.Load()
	e.mu.Lock()
	servers := make(map[string][]tn.Tool, len(e.mcp))
	ofServer := map[string]bool{}
	for name, src := range e.mcp {
		servers[name] = src.Tools
		for _, t := range src.Tools {
			ofServer[t.Name] = true
		}
	}
	e.mu.Unlock()
	for _, t := range tk.Tools() {
		if ofServer[t.Name] {
			continue // under mcp.<server>, below
		}
		e.cmRegisterTool(cs, "tools."+codemode.Segment(t.Name), t)
	}
	for op, name := range cmAliases {
		if t, ok := tk.Get(name); ok {
			e.cmRegisterTool(cs, op, t)
		}
	}
	for name, tools := range servers {
		e.cmRegisterMCP(cs, name, tools)
	}
	cmRegisterHelpers(cs.reg, func(ctx context.Context, cmd string) (any, error) {
		// $ takes no options: the script's own limit (timeout_ms) stops the command.
		return e.cmInvoke(ctx, cs, codemode.OpShell, "bash", map[string]any{"command": cmd, "timeout": float64(cmMaxTimeout.Milliseconds())})
	})
}

// cmAliases are the namespace ops that name a Karya tool.
var cmAliases = map[string]string{
	"skills.search": "skill_search", "skills.load": "skill",
	"agent.run": "task",
	"web.fetch": "web_fetch", "web.search": "web_search",
}

// cmRegisterMCP adds one server's tools as mcp.<server>.<tool>.
func (e *Toolnexus) cmRegisterMCP(cs *cmSession, server string, tools []tn.Tool) {
	prefix := tn.Sanitize(server) + "_"
	for _, t := range tools {
		e.cmRegisterTool(cs, "mcp."+codemode.Segment(server)+"."+codemode.Segment(strings.TrimPrefix(t.Name, prefix)), t)
	}
}

// cmAddMCP registers a server that connected after sessions started their
// scripts; their next script sees it (the registry's revision moved). A
// server that connects again replaces its old ops.
func (e *Toolnexus) cmAddMCP(server string, tools []tn.Tool) {
	for _, cs := range e.cmStarted() {
		cmUnregisterMCP(cs, server)
		e.cmRegisterMCP(cs, server, tools)
	}
}

// cmDropMCP removes a server that went away from every session's scripts:
// a later script that calls it fails its check.
func (e *Toolnexus) cmDropMCP(server string) {
	for _, cs := range e.cmStarted() {
		cmUnregisterMCP(cs, server)
	}
}

func cmUnregisterMCP(cs *cmSession, server string) {
	prefix := "mcp." + codemode.Segment(server) + "."
	for _, op := range cs.reg.Operations() {
		if strings.HasPrefix(op.Name, prefix) && cs.reg.Unregister(op.Name) {
			cs.mu.Lock()
			delete(cs.opTool, op.Name)
			cs.mu.Unlock()
		}
	}
}

// cmStarted are the sessions whose script runtime exists (the others
// register everything when they start).
func (e *Toolnexus) cmStarted() []*cmSession {
	e.cm.mu.Lock()
	var all []*cmSession
	for _, cs := range e.cm.sess {
		all = append(all, cs)
	}
	e.cm.mu.Unlock()
	var out []*cmSession
	for _, cs := range all {
		cs.mu.Lock()
		if cs.reg != nil {
			out = append(out, cs)
		}
		cs.mu.Unlock()
	}
	return out
}

func (e *Toolnexus) cmRegisterTool(cs *cmSession, op string, t tn.Tool) {
	schema, _ := json.Marshal(t.InputSchema)
	if len(t.InputSchema) == 0 {
		schema = nil
	}
	name := t.Name
	err := cs.reg.Register(cm.Operation{Name: op, Description: t.Description, InputSchema: schema,
		SideEffects: sideEffect(t.Hints),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return e.cmInvoke(ctx, cs, op, name, args)
		}})
	if err != nil {
		log.Printf("karyad: session %s: code mode: %v", cs.id, err)
		return
	}
	cs.mu.Lock()
	cs.opTool[op] = name
	cs.mu.Unlock()
}

func sideEffect(h *tn.ToolHints) cm.SideEffect {
	switch {
	case h == nil:
		return cm.SideEffectLocal
	case h.OpenWorld:
		return cm.SideEffectExternal
	case h.ReadOnly:
		return cm.SideEffectNone
	}
	return cm.SideEffectLocal
}

// cmRegisterHelpers adds the ops that are not tools: the $ tag (shell runs
// the joined command), describe and sleep.
func cmRegisterHelpers(reg *cm.Registry, shell func(ctx context.Context, cmd string) (any, error)) {
	must := func(op cm.Operation) {
		if err := reg.Register(op); err != nil {
			log.Printf("karyad: code mode: %v", err)
		}
	}
	must(cm.Operation{Name: codemode.OpShell, Description: "the $ tag: run a shell command",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"strings":{"type":"array","items":{"type":"string"}},"values":{"type":"array"}},"required":["strings"]}`),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			parts := toStrings(args["strings"])
			values, _ := args["values"].([]any)
			cmd, err := codemode.ShellCommand(parts, values)
			if err != nil {
				return nil, err
			}
			return shell(ctx, cmd)
		}})
	must(cm.Operation{Name: codemode.OpDescribe, Description: "list namespaces and ops, or show one op's arguments", SideEffects: cm.SideEffectNone,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}}}`),
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			name, _ := args["name"].(string)
			return describeOps(reg, name), nil
		}})
	must(cm.Operation{Name: codemode.OpSleep, Description: "wait", SideEffects: cm.SideEffectNone,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"ms":{"type":"number"}},"required":["ms"]}`),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			ms, _ := args["ms"].(float64)
			d := min(time.Duration(ms)*time.Millisecond, cmSleepMax)
			select {
			case <-ctx.Done():
				return nil, errors.New(markCancelled + "sleep stopped")
			case <-time.After(d):
				return nil, nil
			}
		}})
}

func toStrings(v any) []string {
	a, _ := v.([]any)
	out := make([]string, 0, len(a))
	for _, x := range a {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// describeOps answers describe(name).
func describeOps(reg *cm.Registry, name string) any {
	ops := reg.Operations()
	if name == "" {
		count := map[string]int{}
		for _, op := range ops {
			ns, _, _ := strings.Cut(op.Name, ".")
			switch ns {
			case "meta", "time", "shell":
				continue
			}
			count[ns]++
		}
		return map[string]any{"namespaces": count, "hint": `describe("tools") or describe("mcp.<server>") lists ops; describe("<op>") shows one op's arguments`}
	}
	for _, op := range ops {
		if op.Name == name {
			return map[string]any{"name": op.Name, "description": op.Description, "input_schema": json.RawMessage(nonEmpty(op.InputSchema))}
		}
	}
	var list []map[string]any
	for _, op := range ops {
		if strings.HasPrefix(op.Name, name+".") {
			d, _, _ := strings.Cut(op.Description, "\n")
			list = append(list, map[string]any{"name": op.Name, "about": clip(d, 160)})
		}
	}
	if list == nil {
		return map[string]any{"error": fmt.Sprintf("nothing named %q", name)}
	}
	return list
}

func nonEmpty(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage(`{}`)
	}
	return b
}

// ---- the bridge -----------------------------------------------------------------

// cmInvoke runs one Karya tool for a script, through the same hooks as a
// direct call. A refusal rejects only this call; a hook that stops the turn
// stops the script. ctx descends from the REPL call's, so it carries the
// turn's values (permission bridge, sub-agent settings).
func (e *Toolnexus) cmInvoke(ctx context.Context, cs *cmSession, op, name string, args map[string]any) (any, error) {
	t, ok := e.tk.Load().Get(name)
	if !ok {
		return nil, fmt.Errorf("tool %s is not available", name)
	}
	e.cmu.Lock()
	sc := e.clients[cs.id]
	e.cmu.Unlock()
	if sc == nil {
		return nil, errors.New(markStopped + "the session has no live turn")
	}
	cs.mu.Lock()
	stopped := cs.stop
	cs.mu.Unlock()
	if stopped != nil {
		return nil, errors.New(markStopped + stopped.Error())
	}
	id := fmt.Sprintf("cm-%s-%d", shortID(cs.id), cs.seq.Add(1))
	hk := sc.sharedHooks(e)
	ov, err := hk.BeforeTool(ctx, tn.BeforeToolEvent{Name: name, Args: args, ID: id, Hints: t.Hints})
	if err != nil {
		cs.mu.Lock()
		cs.stop = err
		cs.mu.Unlock()
		return nil, errors.New(markStopped + err.Error())
	}
	if ov != nil {
		if ov.Result != nil {
			if ov.Result.IsError {
				return nil, errors.New(markDenied + ov.Result.Output)
			}
			return ov.Result.Output, nil
		}
		if ov.Args != nil {
			args = ov.Args
		}
	}
	ti, _ := ctx.Value(turnKey{}).(*turnInfo)
	parent := ""
	if v, ok := ctx.Value(replCallKey{}).(string); ok {
		parent = v
	}
	if ti != nil && ti.h.OnChild != nil {
		ti.h.OnChild(ChildEvent{Parent: parent, Agent: "script", Kind: "tool_call", ID: id, Tool: name, Args: args})
	}
	res, err := t.Execute(args, &tn.ToolContext{Ctx: ctx, CallID: id})
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New(markCancelled + err.Error())
		}
		return nil, errors.New(markNetwork + err.Error())
	}
	if aov, err := sc.afterToolCore(ctx, tn.AfterToolEvent{Name: name, Args: args, Result: res, ID: id}); err != nil {
		return nil, errors.New(markStopped + err.Error())
	} else if aov != nil && aov.Result != nil {
		res = *aov.Result
	}
	if ti != nil && ti.h.OnChild != nil {
		ti.h.OnChild(ChildEvent{Parent: parent, Agent: "script", Kind: "tool_result", ID: id, Tool: name, Output: res.Output, IsError: res.IsError})
	}
	// The per-call follow-ups a direct call gets (todo tracking, language
	// server diagnostics for edited files) ride on the REPL result.
	aev := tn.AfterToolEvent{Name: name, Args: args, Result: res, ID: id}
	if extra := strings.TrimSpace(e.todos.after(cs.id, aev) + e.lspAfterTool(ctx, cs.id, aev)); extra != "" {
		cs.mu.Lock()
		cs.notes = append(cs.notes, extra)
		cs.mu.Unlock()
	}
	if res.IsError {
		if cmWebTools[name] || t.Source == tn.SourceMCP && ctx.Err() == nil && looksNetwork(res.Output) {
			return nil, errors.New(markNetwork + res.Output)
		}
		return nil, errors.New(res.Output)
	}
	return res.Output, nil
}

type replCallKey struct{}

// cmWebTools fail on the network's account, never the script's.
var cmWebTools = map[string]bool{"web_fetch": true, "web_search": true, "webfetch": true, "websearch": true}

func looksNetwork(s string) bool {
	s = strings.ToLower(s)
	for _, w := range []string{"connection refused", "timeout", "timed out", "no such host", "connection reset", "eof"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func shortID(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// ---- REPL ---------------------------------------------------------------------

// replOut is what REPL returns to the model (as JSON text).
type replOut struct {
	OK          bool                  `json:"ok"`
	Phase       string                `json:"phase,omitempty"` // check | run
	Value       any                   `json:"value,omitempty"`
	Console     []string              `json:"console,omitempty"`
	Error       string                `json:"error,omitempty"`
	Diagnostics []codemode.Diagnostic `json:"diagnostics,omitempty"`
	Handle      int64                 `json:"handle,omitempty"`
	Detached    bool                  `json:"detached,omitempty"`
	Pending     bool                  `json:"pending,omitempty"`
	Calls       []dryCall             `json:"calls,omitempty"`
	Note        string                `json:"note,omitempty"`
	Notes       []string              `json:"notes,omitempty"` // follow-ups from the calls (todo reminders, diagnostics)
}

type dryCall struct {
	codemode.Call
	Tool    string `json:"tool,omitempty"`
	Verdict string `json:"verdict"` // allow | ask | deny
}

func (e *Toolnexus) runREPL(ctx context.Context, cs *cmSession, callID, code string, dry bool, timeout time.Duration) (tn.ToolResult, error) {
	cs.mu.Lock()
	cs.stop = nil
	cs.mu.Unlock()
	s, eng := e.cmEnsure(cs)
	calls, diags := codemode.Analyze(eng, code, nil)
	if len(diags) > 0 {
		out := replOut{Phase: "check", Error: "the program has errors; nothing ran", Diagnostics: diags}
		return e.cmFinish(ctx, cs, out, true), nil
	}
	if dry {
		out := replOut{OK: true, Phase: "check", Note: "dry run: nothing ran; PreToolUse hooks are not consulted until a call really runs"}
		for _, c := range calls {
			out.Calls = append(out.Calls, e.cmVerdict(ctx, cs, c))
		}
		return tn.ToolResult{Output: cmJSON(out)}, nil
	}
	// The handlers see the turn's values through the run's context. The
	// turn's cancel reaches the script only while REPL waits on it: a script
	// that goes on in the background outlives the turn, for Poll.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(context.WithValue(ctx, replCallKey{}, callID)))
	unlink := context.AfterFunc(ctx, cancel)
	r := s.Run(runCtx, code, cm.RunOptions{Timeout: timeout})
	unlink()
	if !r.Detached && !r.Pending {
		cancel()
	}
	out := replOut{OK: r.OK, Phase: "run", Value: r.Value, Handle: r.Handle, Detached: r.Detached, Pending: r.Pending}
	if !r.Detached && !r.Pending {
		out.Handle = 0 // nothing left to poll
	}
	for _, ev := range r.Events {
		if ev.Kind == "output" {
			out.Console = append(out.Console, ev.Text)
		}
	}
	if r.NotRun {
		out.Phase = "check"
	}
	if !r.OK && !r.Detached {
		out.Error = r.Error
		for _, d := range r.Diagnostics {
			out.Diagnostics = append(out.Diagnostics, codemode.Diagnostic{Line: d.Line, Col: d.Col, Kind: d.Kind, Message: d.Message, Hint: codemode.Hint(d.Hint), Snippet: d.Snippet})
		}
	}
	if r.Detached {
		out.Note = fmt.Sprintf("still running as handle %d; collect it with Poll", r.Handle)
	}
	cs.mu.Lock()
	stop := cs.stop
	cs.stop = nil
	out.Notes, cs.notes = cs.notes, nil
	cs.mu.Unlock()
	if stop != nil {
		// A hook stopped the turn: as for a direct call, the turn ends.
		s.Cancel(r.Handle)
		return tn.ToolResult{Output: cmJSON(out), IsError: true}, stop
	}
	failed := !r.OK && !r.Detached && ctx.Err() == nil && modelCaused(r)
	return e.cmFinish(ctx, cs, out, failed), nil
}

// modelCaused: the script failed through its own fault (syntax, unknown op,
// bad arguments, an uncaught error), not a refusal, a cancel or the network.
func modelCaused(r cm.RunResult) bool {
	text := r.Error
	for _, d := range r.Diagnostics {
		text += "\n" + d.Message
	}
	for _, m := range []string{markDenied, markCancelled, markNetwork, markStopped} {
		if strings.Contains(text, strings.TrimSpace(m)) {
			return false
		}
	}
	// A time limit, a cancel or the session ending is not a sign the model
	// cannot write programs.
	for _, m := range []string{"context canceled", "deadline exceeded", "session is closed", "session closed"} {
		if strings.Contains(text, m) {
			return false
		}
	}
	return true
}

// cmFinish counts a failure (or clears the count), switches the session to
// normal tools at the threshold, and renders the result.
func (e *Toolnexus) cmFinish(ctx context.Context, cs *cmSession, out replOut, failed bool) tn.ToolResult {
	cs.mu.Lock()
	if failed {
		cs.fails++
	} else if out.OK {
		cs.fails = 0
	}
	n := cs.fails
	cs.mu.Unlock()
	if failed && n >= e.fallbackAfter() {
		out.Note = e.cmFallBack(ctx, cs, n)
	}
	return tn.ToolResult{Output: cmJSON(capParts(out)), IsError: !out.OK && !out.Detached}
}

// capParts cuts the value and the console so the rendered result stays
// under the tool output cap with its handle, error and notes intact (the
// cap on the whole text would cut through the JSON).
func capParts(out replOut) replOut {
	// The value may take half the cap; the console gets what the value left.
	part, room := maxToolBytes/2, maxToolBytes*3/4
	if out.Value != nil {
		v, clipped := clipStrings(out.Value)
		out.Value = v
		b, err := json.Marshal(v)
		if err == nil && len(b) > part {
			s, isText := v.(string)
			if !isText {
				s = string(b)
			}
			// Escaping can double a text's size; cut by its size as JSON.
			v = capTotal(s, max(maxToolLine, min(len(s), part)*part/len(b)))
			out.Value = v
			clipped = true
			out.Notes = append(out.Notes, fmt.Sprintf("the value was %d bytes as JSON and is cut to the cap; return less (or a summary) to see it all", len(b)))
		} else if clipped {
			out.Notes = append(out.Notes, "a very long line in the value is cut")
		}
		b, _ = json.Marshal(v)
		room -= len(b)
	}
	for i, text := range out.Console {
		text, _ = clipLines(text)
		size := len(cmJSON(text))
		if size > room {
			rest := len(out.Console) - i
			out.Console = out.Console[:i]
			if room > 2*maxToolLine { // part of it is worth having
				out.Console = append(out.Console, capTotal(text, min(len(text), room)*room/size))
				rest--
			}
			if rest > 0 {
				out.Console = append(out.Console, fmt.Sprintf("[%d more console lines cut]", rest))
			}
			break
		}
		out.Console[i] = text
		room -= size
	}
	return out
}

// clipStrings clips the very long lines of every text in a script's value,
// as capOutput does for a tool's output.
func clipStrings(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		return clipLines(x)
	case []any:
		out, cut := make([]any, len(x)), false
		for i, e := range x {
			c, ok := clipStrings(e)
			out[i], cut = c, cut || ok
		}
		return out, cut
	case map[string]any:
		out, cut := make(map[string]any, len(x)), false
		for k, e := range x {
			c, ok := clipStrings(e)
			out[k], cut = c, cut || ok
		}
		return out, cut
	}
	return v, false
}

// isCodeModeResult: s is what REPL or Poll returned, one line of JSON whose
// texts are already clipped line by line.
func isCodeModeResult(s string) bool {
	for _, p := range []string{`{"ok":true,"phase":"`, `{"ok":false,"phase":"`, `{"done":true,"events":[`, `{"done":false,"events":[`} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// cmFallBack moves the session to normal tools: from the model's next step
// in this turn (the tools join the session toolkit) and for later turns (a
// fresh client), and records the fallback against the model.
func (e *Toolnexus) cmFallBack(ctx context.Context, cs *cmSession, n int) string {
	ref := ""
	if p, err := e.ProviderFor(cs.id); err == nil {
		ref = p.label()
	}
	cs.mu.Lock()
	cs.fellBack, cs.fails = true, 0
	tk := cs.tk
	cs.mu.Unlock()
	if tk != nil {
		var add []tn.Tool
		for _, t := range e.tk.Load().Tools() {
			if _, have := tk.Get(t.Name); !have {
				add = append(add, t)
			}
		}
		tk.Register(add...)
	}
	if ref != "" {
		if _, err := codemode.AddFallback(cmRecordPath(), ref, today()); err != nil {
			log.Printf("karyad: session %s: code mode: record fallback: %v", cs.id, err)
		}
	}
	log.Printf("karyad: session %s: code mode off after %d script failures in a row (%s)", cs.id, n, ref)
	e.noteBadModel(ref) // a soft failure for this model; the Code Mode fallback itself stays as it is
	if codeModeFellBack != nil {
		codeModeFellBack(cs.id, ref) // #25: switch model here
	}
	e.cmDropAfterTurn(cs.id)
	return fmt.Sprintf("Code Mode is now off for this session after %d failed programs in a row. The normal tools (read, edit, bash, ...) are available from your next step; call them directly and carry on with the task.", n)
}

// cmDropAfterTurn rebuilds the client for the next turn without breaking the
// one in flight (the turn keeps its client until it ends).
func (e *Toolnexus) cmDropAfterTurn(session string) {
	e.cmu.Lock()
	if sc := e.clients[session]; sc != nil && sc.acp == nil {
		delete(e.clients, session) // the running turn holds sc; the next one builds afresh
	}
	e.cmu.Unlock()
}

// cmVerdict is what the permission gate would do with a literal call, without
// asking anyone or running a hook.
func (e *Toolnexus) cmVerdict(ctx context.Context, cs *cmSession, c codemode.Call) dryCall {
	d := dryCall{Call: c, Verdict: "allow"}
	cs.mu.Lock()
	name := cs.opTool[c.Op]
	cs.mu.Unlock()
	args := c.Args
	if c.Op == codemode.OpShell {
		name = "bash"
	}
	if name == "" {
		return d // a helper: no tool behind it
	}
	d.Tool = name
	t, _ := e.tk.Load().Get(name)
	ti, _ := ctx.Value(turnKey{}).(*turnInfo)
	if ti == nil {
		return d
	}
	ev := tn.BeforeToolEvent{Name: name, Args: args, Hints: t.Hints}
	if limit := narrow(ti.h.Command, nil); limit != nil {
		if ov, _ := limit(ctx, ev); ov != nil && ov.Result != nil {
			d.Verdict = "deny"
			return d
		}
	}
	if ti.h.Mode == ModePlan || e.InPlanMode(cs.id) {
		if ov, _ := e.planGate(cs.id)(ctx, ev); ov != nil && ov.Result != nil {
			d.Verdict = "deny"
			return d
		}
		return d
	}
	if ti.h.Mode == ModeBypass || ti.h.WaitFor == nil || e.allowedSilently(cs.id, ev) {
		return d
	}
	d.Verdict = "ask"
	return d
}

func cmJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprintf(`{"ok":false,"error":%q}`, err.Error())
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// cmClose stops every session's scripts (server shutdown).
func (e *Toolnexus) cmClose() {
	e.cm.mu.Lock()
	all := e.cm.sess
	e.cm.sess = nil
	e.cm.mu.Unlock()
	for _, cs := range all {
		cs.mu.Lock()
		s := cs.s
		cs.mu.Unlock()
		if s != nil {
			s.Close()
		}
	}
}
