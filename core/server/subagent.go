package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"
)

// subagentSoul is Karya's own instruction for a delegated sub-task.
const subagentSoul = `You are a Karya sub-agent. You were given one self-contained task by the main agent, which will only see your final reply.
Work it through with your tools, then reply with a complete, concise report: what you found or changed, with exact paths, identifiers and numbers, and anything left undone. Do not ask the user questions unless a tool needs approval.`

// ChildEvent is a sub-agent's tool activity, reported under the parent's
// task call.
type ChildEvent struct {
	Parent   string // the parent's task/thread call id
	ThreadID string // persistent child thread id (empty for one-shot task sub-agents)
	Agent    string
	Kind     string // "tool_call" | "tool_result" | "text" | "usage"
	ID       string
	Tool     string
	Args     map[string]any
	Output   string
	IsError  bool
	Text     string    // kind text: the child's reply for one step
	Usage    *tn.Usage // kind usage: one model call's tokens
	Context  int       // kind usage: that call's prompt size as reported (0 = unknown)
}

// turnKey carries the running turn into tool calls through their context.
type turnKey struct{}

type turnInfo struct {
	h    TurnHooks
	p    Provider // the turn's model; the sub-agent runs on it
	gate func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error)
	// session is the main session the turn belongs to ("" for a
	// background child, which has no transcript of its own to show).
	session string
	// live is the messages of the turn's newest model call: the transcript
	// in flight, which the store holds only once the turn ends (advisor.go).
	live atomic.Pointer[[]any]
	over atomic.Bool // the turn has ended: what is saved is newer than live
	// depth is the current thread spawn nesting depth (0 = coordinator).
	depth int
	// inFork is true when executing inside a style=fork child thread.
	inFork bool
	// inObserver is true when executing inside an observer worker (no chaining).
	inObserver bool
	// typed is true when a person wrote the thread prompt this runs, not a
	// model or another agent: only then its images are attached as named.
	typed bool
	// from is who a message sent in this turn is from: the main agent when
	// empty (mailbox.go). thread is the thread the turn runs in, if any.
	from   mailSender
	thread *threadEntry
	// bgHost is where a background sub-agent's messages go; h.Host stays
	// empty for it, so it gets no host tools.
	bgHost *Host
}

// taskTool builds the sub-agent tool. The child gets the given tools (never
// task itself: no recursion), the parent turn's permission gate and ask
// bridge, and is cancelled with the parent turn. "agent" picks a sub-agent
// type: general (all tools), explore (read-only tools), or one defined in
// ~/.karya/agents or <folder>/.karya/agents.
func (e *Toolnexus) taskTool(childTools []tn.Tool) tn.Tool {
	types := subagentTypes(childTools, agentDirs(e.root))
	built := map[string]tn.Tool{}
	limits := map[string]int{}
	names := make([]string, 0, len(types))
	var menu strings.Builder
	ctxTool := e.sessionContextTool() // every sub-agent can read the conversation that started it (sessioncontext.go)
	for _, ty := range types {
		limits[ty.Name] = e.childMaxTurns(ty)
		a := agents.New("task", agents.Spec{Does: ty.Does, Tools: append(append([]tn.Tool(nil), ty.Tools...), ctxTool, e.messageParentTool()), Soul: ty.Soul + sessionContextSoul + messageParentSoul,
			Budget: &agents.Budget{MaxTurns: limits[ty.Name] + childReportCalls}}) // the report comes after the limit (subagent_limit.go)
		built[ty.Name] = a.AsToolWith(e.optionsFor(ty))
		names = append(names, ty.Name)
		fmt.Fprintf(&menu, "\n- %s: %s", ty.Name, ty.Does)
	}
	t := built["general"]
	t.Description = "Delegate a self-contained sub-task (a broad search, an investigation, a side change) to a sub-agent with its own context. Say what to do and what to report; it can read this conversation itself (session_context), so do not paste it. It returns only its final report. Sub-agent types (agent):" + menu.String()
	if props, _ := t.InputSchema["properties"].(map[string]any); props != nil {
		props["agent"] = map[string]any{"type": "string", "enum": names, "description": "Sub-agent type (default general)."}
	}
	t.Execute = func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		if p, _ := args["prompt"].(string); strings.TrimSpace(p) == "" { // toolnexus passes a non-object argument as {}
			return tn.ToolResult{IsError: true, Output: "task needs a prompt"}, nil
		}
		name, _ := args["agent"].(string)
		if name == "" {
			name = "general"
		}
		bt, ok := built[name]
		if !ok {
			return tn.ToolResult{IsError: true, Output: fmt.Sprintf("unknown sub-agent type %q (have: %s)", name, strings.Join(names, ", "))}, nil
		}
		a := make(map[string]any, len(args))
		for k, v := range args {
			if k != "agent" {
				a[k] = v
			}
		}
		if name == advisorName {
			a["prompt"] = e.advisorPrompt(tc, a["prompt"].(string))
		}
		a["prompt"] = notMail(a["prompt"].(string))
		start := time.Now()
		var ti *turnInfo
		if tc != nil && tc.Ctx != nil {
			ti, _ = tc.Ctx.Value(turnKey{}).(*turnInfo)
		}
		var callID string
		if tc != nil {
			callID = tc.CallID
		}
		var startProv Provider
		var startSess string
		var startHooks TurnHooks
		if ti != nil {
			startProv, startSess, startHooks = ti.p, ti.session, ti.h
		}
		e.fireSubagentStart(context.Background(), startSess, startProv, startHooks, callID, name)
		limited := &childRun{limit: limits[name]}
		run := tn.ToolContext{Ctx: context.Background()}
		if tc != nil {
			run = *tc
			if run.Ctx == nil {
				run.Ctx = context.Background()
			}
		}
		run.Ctx = context.WithValue(run.Ctx, childRunKey{}, limited)
		if ti != nil {
			e.openTask(ti.session, callID, name, a["prompt"].(string), ti.bgHost != nil) // messages can reach it (mailbox.go)
		}
		res, err := bt.Execute(a, &run)
		if err == nil {
			res = limited.finish(res)
		}
		if ti != nil {
			res.Output = mailText(res.Output) + e.closeTask(ti.session, callID) // the report cannot pose as a message
		}
		dur := time.Since(start)
		var inTok, outTok, toolUses int
		if tc != nil {
			if st, ok := childStats.LoadAndDelete(tc.CallID); ok {
				c := st.(*childStat)
				inTok = int(c.inTok.Load())
				outTok = int(c.outTok.Load())
				toolUses = int(c.tools.Load())
				if err == nil {
					res.Output += fmt.Sprintf("\n\n<usage>tokens: %d, tool_uses: %d, duration_ms: %d</usage>", c.tokens.Load(), toolUses, dur.Milliseconds())
				}
			}
		}
		e.fireSubagentStop(context.Background(), startSess, startProv, startHooks, callID, name, inTok, outTok, toolUses, dur)
		return res, err
	}
	// Delegating is harmless by itself: every tool the child runs goes
	// through the permission gate on its own.
	t.Hints = &tn.ToolHints{ReadOnly: true}
	return backgroundable(t, e)
}

// childOptions gives a sub-agent the running turn's model, permission gate,
// ask bridge and activity reporting.
func (e *Toolnexus) childOptions(tc *tn.ToolContext) agents.Options {
	return e.childOptionsAs("general", tc)
}

// childOptionsAs is childOptions for a sub-agent of type agentType, which
// its PostToolUse hooks see.
func (e *Toolnexus) childOptionsAs(agentType string, tc *tn.ToolContext) agents.Options {
	var ti *turnInfo
	if tc != nil && tc.Ctx != nil {
		ti, _ = tc.Ctx.Value(turnKey{}).(*turnInfo)
	}
	p := e.provider
	if ti != nil {
		p = ti.p
	}
	session := ""
	if ti != nil {
		session = ti.session
	}
	o := agents.Options{LLM: &agents.LLMOptions{BaseURL: p.BaseURL, Style: p.Style, Model: p.Model, APIKey: p.apiKey()},
		Transport: e.childTransport(p, session, roleChild)} // the runtime's client has no PromptCache: the same adapter marks on the wire (cachetel.go)
	if ti == nil {
		// No turn to answer to: nothing that needs approval may run.
		o.Hooks = &tn.Hooks{BeforeTool: func(_ context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
			if needsAsk(ev.Hints) {
				return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: "Permission denied: no user to ask."}}, nil
			}
			return nil, nil
		}}
		o.Hooks.AfterTool = capHook
		return o
	}
	// The loop runs a message's tool calls concurrently, so each child is
	// tied to its own task call by id, never by order.
	parent := tc.CallID
	st := &childStat{}
	childStats.Store(parent, st)
	report := func(c ChildEvent) {
		switch c.Kind {
		case "tool_call":
			st.tools.Add(1)
		case "usage":
			st.inTok.Add(int64(c.Usage.PromptTokens))
			st.outTok.Add(int64(c.Usage.CompletionTokens))
			st.tokens.Add(int64(c.Usage.PromptTokens + c.Usage.CompletionTokens))
		}
		if ti.h.OnChild != nil {
			c.Parent, c.Agent = parent, "task"
			ti.h.OnChild(c)
		}
	}
	o.WaitFor = ti.h.WaitFor
	child := e.taskChild(ti, parent)
	o.Hooks = &tn.Hooks{
		BeforeTool: func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
			report(ChildEvent{Kind: "tool_call", ID: ev.ID, Tool: ev.Name, Args: ev.Args})
			if r := e.childCall(ctx, ti, child, ev); r != nil { // read-only, and only this turn can answer
				return &tn.ToolOverride{Result: r}, nil
			}
			if ti.gate != nil {
				return ti.gate(withAgentIdentity(ctx, parent, agentType), ev)
			}
			return nil, nil
		},
		AfterLLM: func(_ context.Context, ev tn.AfterLLMEvent) error {
			if txt := respText(ev.Response); txt != "" {
				report(ChildEvent{Kind: "text", Text: txt})
			}
			if u := respUsage(ev.Response); u != nil {
				uo, _ := ev.Response["usage"].(map[string]any)
				report(ChildEvent{Kind: "usage", Usage: u, Context: contextOf(uo)})
			}
			return nil
		},
		AfterTool: func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
			capped := capResult(nil, ev.Result) // before anything sees it (toolcap.go)
			if capped != nil {
				ev.Result = *capped.Result
			}
			report(ChildEvent{Kind: "tool_result", ID: ev.ID, Tool: ev.Name, Output: ev.Result.Output, IsError: ev.Result.IsError})
			// PostToolUse(Failure) hooks see sub-agent calls like the main
			// turn's, tagged with the sub-agent (hookfire.go).
			ov, err := e.postTool(ctx, ti.session, ti.p, ti.h, ev, map[string]any{"agent_id": parent, "agent_type": agentType})
			if ov == nil && err == nil {
				return capped, nil
			}
			return ov, err
		},
		AfterRound: e.taskRound(ti.session, parent), // messages sent to it while it works
	}
	return o
}

var bgSeq atomic.Int64

// childStat counts a running sub-agent's tool uses and tokens for the usage
// block on its result (keyed by the parent's task call id).
type childStat struct{ tools, tokens, inTok, outTok atomic.Int64 }

var childStats sync.Map

// backgroundable adds run_in_background to the task tool. A background
// child gets its own context (it outlives the turn that started it), the
// parent's model, and no user to ask: outside bypass mode anything that
// needs approval is refused. When it finishes, its report starts a fresh
// turn in the parent session, so the main agent hears back on its own.
func backgroundable(t tn.Tool, e *Toolnexus) tn.Tool {
	props, _ := t.InputSchema["properties"].(map[string]any)
	if props != nil {
		props["run_in_background"] = map[string]any{"type": "boolean",
			"description": "Run the sub-agent in the background and return at once; its report arrives later as a new message in this session."}
	}
	run := t.Execute
	t.Execute = func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		bg, _ := args["run_in_background"].(bool)
		var ti *turnInfo
		if tc != nil && tc.Ctx != nil {
			ti, _ = tc.Ctx.Value(turnKey{}).(*turnInfo)
		}
		if !bg {
			return run(args, tc)
		}
		if ti == nil || ti.h.Host == nil {
			return tn.ToolResult{Output: "run_in_background is only available in a main session turn", IsError: true}, nil
		}
		h := ti.h.Host
		id := fmt.Sprintf("bg-%d", bgSeq.Add(1))
		child := &turnInfo{p: ti.p, h: TurnHooks{Mode: ti.h.Mode}, session: ti.session, bgHost: h}
		if ti.h.Mode != ModeBypass {
			child.gate = func(_ context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
				if needsAsk(ev.Hints) {
					return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true,
						Output: "Permission denied: background sub-agents cannot ask the user; run it in the foreground for this."}}, nil
				}
				return nil, nil
			}
		}
		if e != nil {
			// PreToolUse hooks and a command's allowed-tools hold in the
			// background too; the no-ask refusal comes first, so a hook's
			// "allow" cannot stand in for the user.
			asks := child.gate
			hooked := e.toolGate(ti.session, ti.p, TurnHooks{Mode: ti.h.Mode, Command: ti.h.Command})
			child.gate = func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
				if asks != nil {
					if ov, err := asks(ctx, ev); err != nil || ov != nil {
						return ov, err
					}
				}
				if hooked == nil {
					return nil, nil
				}
				return hooked(ctx, ev)
			}
		} else {
			child.gate = narrow(ti.h.Command, child.gate) // a command's allowed-tools hold in the background too
		}
		a := make(map[string]any, len(args))
		for k, v := range args {
			if k != "run_in_background" {
				a[k] = v
			}
		}
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), turnKey{}, child))
		bgTasks.Store(id, bgTask{cancel: cancel, prompt: fmt.Sprint(a["prompt"]), session: h.Session})
		go func() {
			defer bgTasks.Delete(id)
			defer cancel()
			res, err := run(a, &tn.ToolContext{Ctx: ctx, CallID: id})
			status, out := "finished", res.Output
			if ctx.Err() != nil {
				status, out = "stopped", "Stopped by task_stop before it finished."
			} else if err != nil {
				status, out = "failed", err.Error()
			} else if res.IsError {
				status = "failed"
			}
			prompt := fmt.Sprintf("[background task %s %s]\n\n%s", id, status, out)
			if _, err := h.S.Inject(h.Session, prompt, h.Mode); err != nil {
				log.Printf("karyad: session %s: background task %s done but could not report: %v", h.Session, id, err)
			}
		}()
		return tn.ToolResult{Output: fmt.Sprintf("Started background task %s. Its report will arrive as a new message in this session; carry on with other work. thread_send thread=%q reaches it while it works.", id, id)}, nil
	}
	return t
}

// argsJSON is a call's arguments for the wire, which clients may print as
// they are: & < > are not escaped (permit.go argsText).
func argsJSON(m map[string]any) json.RawMessage {
	return json.RawMessage(argsText(m))
}

// respText is the assistant text of one raw model response (OpenAI chat
// or Anthropic messages shape).
func respText(r map[string]any) string {
	var b strings.Builder
	if cs, ok := r["choices"].([]any); ok && len(cs) > 0 {
		if c, ok := cs[0].(map[string]any); ok {
			if msg, ok := c["message"].(map[string]any); ok {
				s, _ := msg["content"].(string)
				b.WriteString(s)
			}
		}
	}
	if parts, ok := r["content"].([]any); ok {
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok && pm["type"] == "text" {
				s, _ := pm["text"].(string)
				b.WriteString(s)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// respUsage reads one raw response's token usage, both shapes.
func respUsage(r map[string]any) *tn.Usage {
	u, ok := r["usage"].(map[string]any)
	if !ok {
		return nil
	}
	n := func(k string) int { f, _ := u[k].(float64); return int(f) }
	out := &tn.Usage{PromptTokens: n("prompt_tokens") + n("input_tokens"), CompletionTokens: n("completion_tokens") + n("output_tokens"),
		CacheReadTokens: n("cache_read_input_tokens"), CacheWriteTokens: n("cache_creation_input_tokens")}
	if d, ok := u["prompt_tokens_details"].(map[string]any); ok { // OpenAI style: cached part of prompt_tokens
		f, _ := d["cached_tokens"].(float64)
		out.CacheReadTokens += int(f)
	}
	if out.PromptTokens+out.CompletionTokens == 0 {
		return nil
	}
	return out
}
