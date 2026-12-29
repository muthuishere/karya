package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	cm "github.com/muthuishere/clicodemode/codemode"
	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"

	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/sysprompt"
)

// Lifecycle hooks (core/hooks) wired into the turn: SessionStart and
// UserPromptSubmit before the prompt goes out, PreToolUse and
// PermissionRequest around the permission gate, PostToolUse(Failure) on each
// result, Stop when the model finishes, Pre/PostCompact around compaction
// and SessionEnd when the server closes.

// hookState is the engine's per-session hook bookkeeping.
type hookState struct {
	started sync.Map // session -> struct{}: SessionStart fired
	start   sync.Map // tool call id -> time.Time, for duration_ms
	extra   sync.Map // tool call id -> []string, PreToolUse additionalContext for the result
}

// maxStopContinues caps how often Stop hooks may send the model back to work
// in one turn.
const maxStopContinues = 8

// Hooks is the engine's dispatcher, for other parts of Karya that fire
// events (worktrees, config changes). nil when hooks are not loaded.
func (e *Toolnexus) Hooks() *hooks.Dispatcher { return e.hk }

func (e *Toolnexus) loadHooks() {
	home, _ := os.UserHomeDir()
	e.hk = hooks.New(home, e.root)
	e.hk.Runtime = hookRuntime{e}
	e.hk.KeyNames = e.hookKeyNames
	for _, p := range e.hk.Config().Problems {
		logf("karyad: hooks: %s", p)
	}
}

// hookKeyNames are the key variables of the engine's current provider
// registry (read at each hook spawn, so a reload counts) and of the active
// provider; command hooks run without them.
func (e *Toolnexus) hookKeyNames() []string {
	var out []string
	if reg := e.Registry(); reg != nil {
		out = reg.KeyEnvNames()
	} else if reg, err := providers.Load(e.hk.Home, e.root); err == nil {
		out = reg.KeyEnvNames()
	}
	if e.provider.KeyEnv != "" {
		out = append(out, e.provider.KeyEnv)
	}
	return out
}

// hookCall is a Call for session's running turn: its mode, its wake-up path
// for asyncRewake hooks, and the provider key to scrub.
func hookCall(ev hooks.Event, session string, p Provider, h TurnHooks, fields map[string]any) hooks.Call {
	c := hooks.Call{Event: ev, Session: session, Mode: h.Mode, Fields: fields}
	if c.Mode == "" {
		c.Mode = ModeDefault
	}
	if h.Host != nil && h.Host.S != nil {
		s, mode := h.Host.S, h.Mode
		c.Wake = func(msg string) {
			if _, err := s.Inject(session, msg, mode); err != nil {
				logf("karyad: hook wake-up for %s dropped: %v", session, err)
			}
		}
	}
	if p.KeyValue != "" {
		c.Secrets = map[string]string{"PROVIDER_KEY": p.KeyValue}
	}
	return c
}

// hookNote frames hook-provided context for the model.
func hookNote(ev hooks.Event, parts []string) string {
	return fmt.Sprintf("[%s hook]\n%s", ev, strings.Join(parts, "\n"))
}

// hookContext is the one place hook additionalContext (and the plain stdout
// of SessionStart/UserPromptSubmit hooks) is delivered to the model. It
// queues it as a reminder, which goes in front of the next prompt or after
// the next tool result, and returns "" (nothing to put inline).
func (e *Toolnexus) hookContext(session string, ev hooks.Event, parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	e.Remind(session, hookNote(ev, parts)) // reminders.go: delivered in the reminder envelope
	return ""
}

var errPromptBlocked = errors.New("prompt blocked by a UserPromptSubmit hook")

// beginTurn fires SessionStart (first turn of the session in this server)
// and UserPromptSubmit. Context they return is added to the prompt; a block
// refuses the prompt.
func (e *Toolnexus) beginTurn(ctx context.Context, session, prompt string, h TurnHooks) (string, error) {
	if e.hk == nil {
		return prompt, nil
	}
	p, _ := e.ProviderFor(session)
	var notes []string
	if _, seen := e.hst.started.LoadOrStore(session, struct{}{}); !seen && e.hk.Has(hooks.SessionStart) {
		src := "startup"
		if msgs, _ := e.store.Get(session); len(msgs) > 0 {
			src = "resume"
		}
		r := e.hk.Fire(ctx, hookCall(hooks.SessionStart, session, p, h, map[string]any{"source": src, "model": p.label()}))
		if n := e.hookContext(session, hooks.SessionStart, r.Context); n != "" {
			notes = append(notes, n)
		}
	}
	if e.hk.Has(hooks.UserPromptSubmit) {
		r := e.hk.Fire(ctx, hookCall(hooks.UserPromptSubmit, session, p, h, map[string]any{"prompt": prompt, "source": "user"}))
		if r.Block || r.Stop {
			why := r.Reason
			if why == "" {
				why = r.StopReason
			}
			return "", fmt.Errorf("%w: %s", errPromptBlocked, why)
		}
		if r.UpdatedPrompt != "" && r.UpdatedPrompt != prompt {
			if h.OnNotice != nil {
				h.OnNotice(fmt.Sprintf("prompt rewritten by a UserPromptSubmit hook\n  was: %s\n  now: %s", clipNote(prompt), clipNote(r.UpdatedPrompt)))
			}
			prompt = sysprompt.Defang(r.UpdatedPrompt) // hook output is trusted no more than a typed prompt
		}
		if n := e.hookContext(session, hooks.UserPromptSubmit, r.Context); n != "" {
			notes = append(notes, n)
		}
	}
	if len(notes) > 0 {
		prompt += "\n\n" + strings.Join(notes, "\n\n")
	}
	return prompt, nil
}

// toolGate is the turn's BeforeTool: PreToolUse hooks, then the permission
// gate (which consults PermissionRequest hooks before it asks). nil when
// neither applies.
func (e *Toolnexus) toolGate(session string, p Provider, h TurnHooks) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	inner := e.toolGateBase(session, p, h)
	return func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		var fixed map[string]any
		if t, ok := e.sessionTool(session, ev.Name); ok {
			inner, refuse := unwrapArguments(t, ev.Args)
			if refuse != nil {
				return refuse, nil
			}
			if inner != nil {
				fixed, ev.Args = inner, inner
			}
		}
		if renamed := normalizeArgs(ev.Name, ev.Args); renamed != nil { // file_path -> path and kin, before anything sees the call
			fixed, ev.Args = renamed, renamed
		}
		if ov := emptyCallResult(ev.Name, ev.Args); ov != nil { // before hooks and the ask: there is nothing to approve
			return ov, nil
		}
		var ov *tn.ToolOverride
		var err error
		if inner != nil {
			ov, err = inner(ctx, ev)
		}
		if err == nil && fixed != nil && (ov == nil || (ov.Result == nil && ov.Args == nil)) {
			return &tn.ToolOverride{Args: fixed}, nil // the call runs with the real names
		}
		return ov, err
	}
}

// argAliases maps the argument names other agents' tools use to Karya's own,
// per tool. A model trained on those sends file_path to write and the call
// fails with "path is required"; the meaning is clear, so Karya accepts it.
var argAliases = map[string]map[string]string{
	"write": {"file_path": "path", "filePath": "path", "filepath": "path"},
	"edit": {"file_path": "path", "filePath": "path", "filepath": "path",
		"old_string": "oldString", "old_str": "oldString", "new_string": "newString", "new_str": "newString"},
	"read": {"file_path": "path", "filePath": "path", "filepath": "path"},
}

// normalizeArgs returns a copy of args with aliased names renamed, or nil when
// nothing needed renaming. A name the tool really has always wins. A call_tool
// wrapper is looked into.
func normalizeArgs(name string, args map[string]any) map[string]any {
	if name == "call_tool" {
		real, _ := args["name"].(string)
		inner, _ := args["arguments"].(map[string]any)
		fixed := normalizeArgs(real, inner)
		if fixed == nil {
			return nil
		}
		cp := make(map[string]any, len(args))
		for k, v := range args {
			cp[k] = v
		}
		cp["arguments"] = fixed
		return cp
	}
	al := argAliases[name]
	if al == nil {
		return nil
	}
	var cp map[string]any
	for from, to := range al {
		v, has := args[from]
		if !has {
			continue
		}
		if cp == nil {
			cp = make(map[string]any, len(args))
			for k, v := range args {
				cp[k] = v
			}
		}
		delete(cp, from)
		if _, exists := args[to]; !exists {
			cp[to] = v
		}
	}
	return cp
}

func (e *Toolnexus) toolGateBase(session string, p Provider, h TurnHooks) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	gate := e.turnGate(session, h) // permission asks, narrowed by a command's allowed-tools
	autoRoute := e.routingCfg().AutoRouteSearch > 0
	if !autoRoute && !e.hk.Has(hooks.PreToolUse) && !e.hk.Has(hooks.PostToolUse) && !e.hk.Has(hooks.PostToolUseFailure) {
		return gate
	}
	pre := e.preToolUse(session, p, h, gate)
	limit := narrow(h.Command, nil) // nil when the turn has no command limits
	var plan func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error)
	if h.Mode == ModePlan || e.InPlanMode(session) {
		plan = e.planGate(session)
	}
	return func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		if plan != nil {
			if ov, _ := plan(ctx, ev); ov != nil {
				return ov, nil
			}
		}
		if limit != nil {
			if ov, _ := limit(ctx, ev); ov != nil {
				return ov, nil
			}
		}
		ov, err := pre(ctx, ev)
		// A hook's "allow" skips the gate, and its updatedInput may change the
		// call: Plan Mode and the command's limits hold for the call that will really run.
		if err == nil && ov != nil && ov.Result == nil && ov.Args != nil {
			re := ev
			re.Args = ov.Args
			if plan != nil {
				if po, _ := plan(ctx, re); po != nil {
					return po, nil
				}
			}
			if limit != nil {
				if lo, _ := limit(ctx, re); lo != nil {
					return lo, nil
				}
			}
		}
		if err == nil && (ov == nil || ov.Result == nil) { // it will run: time it for PostToolUse
			e.hst.start.Store(ev.ID, time.Now())
		} else {
			e.hst.extra.Delete(ev.ID)
		}
		return ov, err
	}
}

// needsArgs are the tools that cannot do anything without arguments, and what
// they need. A reply cut off at the output limit while it writes one of these
// arrives with none.
var needsArgs = map[string]string{
	"bash":        "command",
	"write":       "path and content",
	"edit":        "path and the edit",
	"apply_patch": "patchText",
}

// emptyCallResult answers a call to one of needsArgs that has no arguments,
// before the permission gate (nobody should be asked to approve it) and in
// words that name the likely cause, so the model makes the call smaller
// instead of repeating it. nil for any other call.
func emptyCallResult(name string, args map[string]any) *tn.ToolOverride {
	name, args = unwrapCall(name, args)
	need, ok := needsArgs[name]
	if !ok || len(args) != 0 {
		return nil
	}
	return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: fmt.Sprintf(
		"%s: the call arrived with no arguments (%s is required). Your reply was most likely cut off at the output limit while you were writing it. "+
			"Do not repeat the same call: make it smaller. For a large file use the write tool, or write it in several smaller pieces.", name, need)}}
}

// preToolUse runs PreToolUse hooks, then gate with the (possibly rewritten)
// call.
func (e *Toolnexus) preToolUse(session string, p Provider, h TurnHooks, gate func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error)) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	return func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		var args map[string]any
		if e.hk.Has(hooks.PreToolUse) {
			name, input := unwrapCall(ev.Name, ev.Args)
			r := e.hk.Fire(ctx, hookCall(hooks.PreToolUse, session, p, h, mergeAgentFields(ctx, map[string]any{
				"tool_name": name, "tool_input": input, "tool_use_id": ev.ID})))
			if r.Stop {
				return nil, fmt.Errorf("stopped by a PreToolUse hook: %s", r.StopReason)
			}
			if r.DelegateTo != nil {
				return e.runDelegatedWorker(ctx, session, p, h, r.DelegateTo, ev)
			}
			if r.Block || r.Decision == "deny" {
				why := r.Reason
				if why == "" {
					why = r.DecisionReason
				}
				return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true,
					Output: fmt.Sprintf("Blocked by a PreToolUse hook: %s", why)}}, nil
			}
			if len(r.Context) > 0 {
				e.hst.extra.Store(ev.ID, r.Context)
			}
			if r.UpdatedInput != nil {
				args = r.UpdatedInput
				if ev.Name == "call_tool" && name != ev.Name { // keep the call_tool wrapper
					args = map[string]any{"name": name, "arguments": r.UpdatedInput}
				}
				ev.Args = args
			}
			switch r.Decision {
			case "allow": // the hook vouches for it: no prompt
				return argsOverride(args), nil
			case "ask":
				// The hook wants a person for this call. The gate asks on its
				// own unless it would let the call through silently (bypass, a
				// read-only tool, a docs page, an "always" grant): then ask here.
				// With no one to ask (a background sub-agent), it is refused.
				if h.WaitFor == nil {
					return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true,
						Output: fmt.Sprintf("Permission denied: a PreToolUse hook wants the user to confirm this %s call, and no one can be asked here.", ev.Name)}}, nil
				}
				if gate == nil || e.allowedSilently(session, ev) {
					defer cm.PauseClock(ctx)() // a script's time limit does not count the wait for a person
					ov, err := askOnce(ev, h.WaitFor, r.DecisionReason)
					if ov != nil && ov.Result != nil && ov.Result.IsError {
						e.permissionDenied(ctx, session, h.Mode, ev, "the user did not confirm it")
					}
					return ov, err
				}
			}
		}
		if auto := e.maybeAutoRouteSearch(ctx, session, p, h, ev); auto != nil {
			return e.runDelegatedWorker(ctx, session, p, h, auto, ev)
		}
		if gate != nil {
			ov, err := gate(ctx, ev)
			if err != nil || ov != nil {
				return ov, err
			}
		}
		return argsOverride(args), nil
	}
}

func argsOverride(args map[string]any) *tn.ToolOverride {
	if args == nil {
		return nil
	}
	return &tn.ToolOverride{Args: args}
}

// askOnce asks the user about one call (a PreToolUse hook answered "ask").
func askOnce(ev tn.BeforeToolEvent, waitFor func(tn.Request) (tn.Answer, error), why string) (*tn.ToolOverride, error) {
	q := fmt.Sprintf("A hook asks you to confirm: %s %s", ev.Name, clip(argsText(ev.Args), 300))
	if why != "" {
		q += " (" + why + ")"
	}
	a, err := waitFor(tn.Request{ID: "perm-" + ev.ID, Kind: "approval", Prompt: q + "?",
		Data: map[string]any{"options": []any{AllowOnce, Deny}, "tool": ev.Name}})
	if err != nil {
		return nil, err
	}
	if !a.Ok {
		return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true,
			Output: fmt.Sprintf("Permission denied: the user did not allow this %s call.%s", ev.Name, userSaid(a))}}, nil
	}
	return argsOverride(ev.Args), nil
}

// permissionHooks runs PermissionRequest hooks when the gate is about to ask.
// done = they answered (allow or deny) and the user is not asked.
func (e *Toolnexus) permissionHooks(ctx context.Context, session, mode string, ev tn.BeforeToolEvent) (ov *tn.ToolOverride, done bool, err error) {
	if !e.hk.Has(hooks.PermissionRequest) {
		return nil, false, nil
	}
	p, _ := e.ProviderFor(session)
	name, input := unwrapCall(ev.Name, ev.Args)
	r := e.hk.Fire(ctx, hookCall(hooks.PermissionRequest, session, p, TurnHooks{Mode: mode}, mergeAgentFields(ctx, map[string]any{
		"tool_name": name, "tool_input": input, "tool_use_id": ev.ID})))
	switch {
	case r.Stop:
		return nil, true, fmt.Errorf("stopped by a PermissionRequest hook: %s", r.StopReason)
	case r.Block || r.Decision == "deny":
		why := r.DecisionReason
		if why == "" {
			why = r.Reason
		}
		return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true,
			Output: fmt.Sprintf("Permission denied by a PermissionRequest hook: %s", why)}}, true, nil
	case r.Decision == "allow":
		if r.UpdatedInput != nil {
			args := r.UpdatedInput
			if ev.Name == "call_tool" && name != ev.Name {
				args = map[string]any{"name": name, "arguments": r.UpdatedInput}
			}
			return &tn.ToolOverride{Args: args}, true, nil
		}
		return nil, true, nil
	}
	return nil, false, nil
}

// lifecycleHooks adds the turn's PostToolUse and Stop hooks to hk.
func (e *Toolnexus) lifecycleHooks(hk *tn.Hooks, session string, p Provider, h TurnHooks) {
	if e.hk.Has(hooks.PostToolUse) || e.hk.Has(hooks.PostToolUseFailure) || e.hk.Has(hooks.PreToolUse) {
		hk.AfterTool = func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
			return e.postTool(ctx, session, p, h, ev, nil)
		}
	}
	if e.hk.Has(hooks.Stop) {
		continues := 0
		hk.AfterRound = func(ctx context.Context, ev tn.AfterRoundEvent) (*tn.RoundInjection, error) {
			if !ev.Final || continues >= maxStopContinues {
				return nil, nil
			}
			r := e.hk.Fire(ctx, hookCall(hooks.Stop, session, p, h, map[string]any{
				"stop_hook_active": continues > 0, "last_assistant_message": ev.Text}))
			if !r.Block || r.Stop {
				return nil, nil
			}
			continues++
			return &tn.RoundInjection{Inject: []string{hookNote(hooks.Stop, []string{
				"A Stop hook did not let the turn end yet:", r.Reason})}}, nil
		}
	}
}

// postTool fires PostToolUse (PostToolUseFailure for an error result) and
// adds what the hooks said, plus any PreToolUse context, to the result. sub
// names the sub-agent that made the call (agent_id, agent_type); nil for the
// main turn's own calls.
func (e *Toolnexus) postTool(ctx context.Context, session string, p Provider, h TurnHooks, ev tn.AfterToolEvent, sub map[string]any) (*tn.ToolOverride, error) {
	var notes []string
	if v, ok := e.hst.extra.LoadAndDelete(ev.ID); ok {
		if n := e.hookContext(session, hooks.PreToolUse, v.([]string)); n != "" {
			notes = append(notes, n)
		}
	}
	var dur int64
	if v, ok := e.hst.start.LoadAndDelete(ev.ID); ok {
		dur = time.Since(v.(time.Time)).Milliseconds()
	}
	which := hooks.PostToolUse
	if ev.Result.IsError {
		which = hooks.PostToolUseFailure
	}
	var updated string
	if e.hk.Has(which) {
		name, input := unwrapCall(ev.Name, ev.Args)
		fields := map[string]any{"tool_name": name, "tool_input": input, "tool_use_id": ev.ID,
			"tool_response": map[string]any{"output": ev.Result.Output, "isError": ev.Result.IsError}, "duration_ms": dur}
		if ev.Result.IsError {
			fields["error"] = ev.Result.Output
		}
		for k, v := range sub {
			fields[k] = v
		}
		r := e.hk.Fire(ctx, hookCall(which, session, p, h, fields))
		if r.Stop {
			return nil, fmt.Errorf("stopped by a %s hook: %s", which, r.StopReason)
		}
		if r.UpdatedToolOutput != "" {
			updated = r.UpdatedToolOutput
		}
		if r.Block {
			notes = append(notes, hookNote(which, []string{r.Reason}))
		}
		if n := e.hookContext(session, which, r.Context); n != "" {
			notes = append(notes, n)
		}
	}
	if updated == "" && len(notes) == 0 {
		return nil, nil
	}
	res := ev.Result
	if updated != "" {
		res.Output = updated
	}
	if len(notes) > 0 {
		res.Output += "\n\n" + strings.Join(notes, "\n\n")
	}
	return &tn.ToolOverride{Result: &res}, nil
}

// summarizeHooked is summarize behind PreCompact hooks: a block keeps the
// full context (the compactor treats it as a failed summary).
func (e *Toolnexus) summarizeHooked(ctx context.Context, session string, p Provider, older []any) (string, error) {
	return e.summarizeTriggered(ctx, session, p, "auto", "", older)
}

// summarizeTriggered is summarizeHooked for a named trigger ("auto", or
// "manual" for /compact) with the user's extra instructions on what to keep.
func (e *Toolnexus) summarizeTriggered(ctx context.Context, session string, p Provider, trigger, instructions string, older []any) (string, error) {
	if e.hk.Has(hooks.PreCompact) {
		r := e.hk.Fire(ctx, hookCall(hooks.PreCompact, session, p, TurnHooks{}, map[string]any{
			"trigger": trigger, "custom_instructions": instructions}))
		if r.Block || r.Stop {
			return "", fmt.Errorf("compaction blocked by a PreCompact hook: %s", r.Reason+r.StopReason)
		}
	}
	if instructions == "" {
		return e.summarize(ctx, session, p, older)
	}
	return e.summarizeWith(ctx, session, p, summarizerPrompt+"\nThe user asked for this in particular: "+instructions, older)
}

// postCompact fires PostCompact after a compaction was kept.
func (e *Toolnexus) postCompact(ctx context.Context, session string, p Provider, c Compaction) {
	e.postCompactTriggered(ctx, session, p, "auto", c)
}

// postCompactTriggered is postCompact for a named trigger.
func (e *Toolnexus) postCompactTriggered(ctx context.Context, session string, p Provider, trigger string, c Compaction) {
	if !e.hk.Has(hooks.PostCompact) {
		return
	}
	e.hk.Fire(ctx, hookCall(hooks.PostCompact, session, p, TurnHooks{}, map[string]any{
		"trigger": trigger, "compact_summary": c.Summary, "tokens_before": c.TokensBefore, "tokens_after": c.TokensAfter}))
}

// endSessions fires SessionEnd for every session that started here.
func (e *Toolnexus) endSessions(reason string) {
	if !e.hk.Has(hooks.SessionEnd) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	e.hst.started.Range(func(k, _ any) bool {
		session := k.(string)
		p, _ := e.ProviderFor(session)
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.hk.Fire(ctx, hookCall(hooks.SessionEnd, session, p, TurnHooks{}, map[string]any{"reason": reason}))
		}()
		return true
	})
	wg.Wait()
}

// hookRuntime gives prompt, agent and mcp_tool hooks the engine's models
// and MCP servers.
type hookRuntime struct{ e *Toolnexus }

// hookProvider is session's provider with model swapped in (same provider);
// only HTTP model APIs can answer a hook.
func (r hookRuntime) hookProvider(session, model string) (Provider, error) {
	p, err := r.e.ProviderFor(session)
	if err != nil {
		return p, err
	}
	if len(p.ACP) > 0 || len(p.Exec) > 0 {
		return p, errors.New("prompt and agent hooks need an HTTP model provider")
	}
	if model != "" {
		if reg := r.e.Registry(); reg != nil && strings.Contains(model, "/") { // provider/model
			if q, err := r.e.fromRef(reg, model); err == nil && q.kind() == providers.KindHTTP {
				return q, nil
			}
		}
		p.Model = model
	}
	return p, nil
}

func (r hookRuntime) Prompt(ctx context.Context, session, model, system, prompt string) (string, error) {
	p, err := r.hookProvider(session, model)
	if err != nil {
		return "", err
	}
	c := tn.CreateClient(tn.ClientOptions{
		BaseURL:      p.BaseURL,
		Style:        p.Style,
		Model:        p.Model,
		APIKeyEnv:    p.KeyEnv,
		APIKey:       p.apiKey(),
		Headers:      p.Headers,
		SystemPrompt: system,
		MaxTurns:     1,
		HTTPClient:   r.e.oneShot(session, roleHook, p), // metered, not marked, like a summary (cachetel.go)
	})
	res, err := c.Run(ctx, prompt, nil)
	if err != nil {
		return "", logSafe(p, err) // a failed hook is logged
	}
	return res.Text, nil
}

// Agent runs a read-only verifier: the folder's read-only tools, nothing
// that needs approval.
func (r hookRuntime) Agent(ctx context.Context, session, model, prompt string) (string, error) {
	p, err := r.hookProvider(session, model)
	if err != nil {
		return "", err
	}
	var ro []tn.Tool
	for _, t := range r.e.tk.Load().Tools() {
		if t.Hints != nil && t.Hints.ReadOnly && t.Name != "task" {
			ro = append(ro, t)
		}
	}
	a := agents.New("hook_check", agents.Spec{Does: "verifies a lifecycle event", Tools: ro, Soul: exploreSoul})
	t := a.AsToolWith(func(*tn.ToolContext) agents.Options {
		return agents.Options{
			LLM:       &agents.LLMOptions{BaseURL: p.BaseURL, Style: p.Style, Model: p.Model, APIKey: p.apiKey()},
			Transport: r.e.childTransport(p, session, roleChild), // same cache adapter and metering as sub-agents (cachetel.go)
			Hooks: &tn.Hooks{BeforeTool: func(_ context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
				if needsAsk(ev.Hints) {
					return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: "Permission denied: a hook agent is read-only."}}, nil
				}
				return nil, nil
			}, AfterTool: capHook},
		}
	})
	res, err := t.Execute(map[string]any{"prompt": prompt}, &tn.ToolContext{Ctx: ctx})
	if err != nil {
		return "", logSafe(p, err)
	}
	if res.IsError {
		return "", logSafe(p, fmt.Errorf("hook agent: %s", clip(res.Output, 200)))
	}
	return res.Output, nil
}

func (r hookRuntime) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	r.e.mu.Lock()
	src := r.e.mcp[server]
	r.e.mu.Unlock()
	if src == nil {
		return "", false, fmt.Errorf("MCP server %q is not connected", server)
	}
	want := tn.Sanitize(server) + "_" + tn.Sanitize(tool)
	for _, t := range src.Tools {
		if t.Name == want || t.Name == tool {
			res, err := t.Execute(args, &tn.ToolContext{Ctx: ctx})
			if err != nil {
				return "", false, err
			}
			return res.Output, res.IsError, nil
		}
	}
	return "", false, fmt.Errorf("MCP server %q has no tool %q", server, tool)
}

func init() { queries["hooks"] = queryHooks }

// queryHooks answers /hooks: what is loaded and what was left out.
// "/hooks trust" trusts the folder's current hook set; "/hooks reload"
// re-reads every source.
func queryHooks(s *Server, ctx context.Context, _, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok || e.hk == nil {
		return "", errors.New("engine not ready")
	}
	var b strings.Builder
	switch strings.TrimSpace(arg) {
	case "trust":
		n, err := hooks.Trust(e.hk.Home, e.root)
		if err != nil {
			return "", err
		}
		if n == 0 {
			b.WriteString("this folder has no hooks to trust\n")
		} else {
			fmt.Fprintf(&b, "trusted %d folder hook(s); they run from now on, until they change\n", n)
		}
		e.hk.Reload()
		e.fireEvent(ctx, hooks.ConfigChange, "", map[string]any{"source": "hooks"})
	case "reload":
		e.hk.Reload()
		e.fireEvent(ctx, hooks.ConfigChange, "", map[string]any{"source": "hooks"})
	case "":
	default:
		return "", fmt.Errorf("usage: /hooks [trust|reload]")
	}
	c := e.hk.Config()
	for _, src := range c.Sources {
		fmt.Fprintf(&b, "source  %s\n", src)
	}
	have := false
	for _, ev := range hooks.FiredEvents() {
		if n := c.Count(ev); n > 0 {
			fmt.Fprintf(&b, "%-20s %d\n", ev, n)
			have = true
		}
	}
	if !have {
		b.WriteString("no hooks configured (\"hooks\" in ~/.karya/karya.json or .karya/karya.json)\n")
	}
	for _, p := range c.Problems {
		fmt.Fprintf(&b, "! %s\n", p)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// clipNote shortens a prompt for a one-line notice.
func clipNote(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "..."
	}
	return s
}

// stopFailureType classifies a failed turn's error for the StopFailure hook.
func stopFailureType(err error) string {
	var pe *tn.ProviderError
	if !errors.As(err, &pe) {
		return "other"
	}
	switch {
	case pe.Status == 400:
		return "invalid_request"
	case pe.Status == 401, pe.Status == 402, pe.Status == 403:
		return "auth"
	case pe.Status == 429:
		return "rate_limit"
	case pe.Status == 529, pe.Status == 503:
		return "overloaded"
	}
	return "other"
}

// StopFailure fires the StopFailure hook for a turn that ended in err: the
// hook can alert, recover or suggest /rewind. Observe-only; the message is
// redacted and capped.
func (e *Toolnexus) StopFailure(ctx context.Context, session string, h TurnHooks, err error) {
	if e.hk == nil || err == nil || errors.Is(err, errPromptBlocked) || !e.hk.Has(hooks.StopFailure) {
		return
	}
	p, _ := e.ProviderFor(session)
	msg := err.Error()
	if p.KeyValue != "" {
		msg = string(keys.Redact([]byte(msg), map[string]string{"PROVIDER_KEY": p.KeyValue}))
	}
	fields := map[string]any{"error_type": stopFailureType(err), "message": clip(msg, 500), "model": p.label()}
	var pe *tn.ProviderError
	if errors.As(err, &pe) {
		fields["status"] = pe.Status
	}
	e.hk.Fire(ctx, hookCall(hooks.StopFailure, session, p, h, fields))
}

// NotifyInput fires the Notification hooks: a turn is waiting for the
// user's answer (a permission prompt or a question). It only tells; a
// hook cannot answer for the user here.
func (e *Toolnexus) NotifyInput(ctx context.Context, session, message string) {
	if e.hk == nil || !e.hk.Has(hooks.Notification) {
		return
	}
	p, _ := e.ProviderFor(session)
	e.hk.Fire(ctx, hookCall(hooks.Notification, session, p, TurnHooks{}, map[string]any{
		"notification_type": "input_needed",
		"message":           clipNote(message),
	}))
}
