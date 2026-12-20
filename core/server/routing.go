package server

// Subagent routing, delegation, lifecycle hooks, and per-agent token accounting (issue #56).
//
// Covers:
//   (a) Default subagent model & effort (config + KARYA_SUBAGENT_MODEL / KARYA_SUBAGENT_EFFORT)
//       plus per-agent-file effort.
//   (b) LockAgentModel (config + KARYA_LOCK_AGENT_MODEL): agent file's model wins over
//       any call-site model override.
//   (c) Subagent identity (agent_id, agent_type) propagated through context to every hook,
//       plus SubagentStart / SubagentStop events fired with token/tool/duration usage.
//   (d) PreToolUse hookSpecificOutput.delegateTo: blocks the original call and runs the
//       delegated worker directly without wasting a refusal turn.
//   (e) Built-in routing of long read/search chains (>= AutoRouteSearch consecutive calls)
//       to the cheap explore worker.
//   (f) Rule-based multi-file output delegation (never Haiku-class, >= 2 files).
//   (g) Per-agent token/call/tool usage ledger + "agent_usage" query.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/hooks"
)

func init() {
	queries["agent_usage"] = queryAgentUsage
}

// ---- (c) Subagent identity in context -------------------------------------

type agentIdentKey struct{}

type agentIdentity struct {
	ID   string
	Type string
}

func withAgentIdentity(ctx context.Context, id, kind string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if id == "" && kind == "" {
		return ctx
	}
	return context.WithValue(ctx, agentIdentKey{}, agentIdentity{ID: id, Type: kind})
}

func agentIdentityFrom(ctx context.Context) (id, kind string) {
	if ctx == nil {
		return "", ""
	}
	if a, ok := ctx.Value(agentIdentKey{}).(agentIdentity); ok {
		return a.ID, a.Type
	}
	return "", ""
}

// mergeAgentFields stamps agent_id and agent_type onto a hook field map when
// ctx belongs to a subagent/thread (never overwriting explicit keys).
func mergeAgentFields(ctx context.Context, fields map[string]any) map[string]any {
	id, kind := agentIdentityFrom(ctx)
	if id == "" && kind == "" {
		return fields
	}
	if fields == nil {
		fields = map[string]any{}
	}
	if id != "" {
		if _, ok := fields["agent_id"]; !ok {
			fields["agent_id"] = id
		}
	}
	if kind != "" {
		if _, ok := fields["agent_type"]; !ok {
			fields["agent_type"] = kind
		}
	}
	return fields
}

// ---- (a-b) Subagent routing config & model/effort resolution --------------

type routingConfig struct {
	SubagentModel       string
	SubagentEffort      string
	LockAgentModel      bool
	AutoRouteSearch     int
	OutputDelegateModel string
}

type routingState struct {
	mu          sync.Mutex
	overrideCfg *routingConfig // optional test/runtime override
	usage       map[string]map[string]*AgentUsageEntry
	searchRun   map[string]int // session -> consecutive read/search tool calls in current turn
}

func (e *Toolnexus) routingCfg() routingConfig {
	e.routing.mu.Lock()
	ov := e.routing.overrideCfg
	e.routing.mu.Unlock()
	if ov != nil {
		return *ov
	}
	var cfg routingConfig
	if reg := e.Registry(); reg != nil {
		cfg.SubagentModel = reg.SubagentModel
		cfg.SubagentEffort = reg.SubagentEffort
		cfg.LockAgentModel = reg.LockAgentModel
		cfg.AutoRouteSearch = reg.AutoRouteSearch
		cfg.OutputDelegateModel = reg.OutputDelegateModel
	}
	if v := strings.TrimSpace(os.Getenv("KARYA_SUBAGENT_MODEL")); v != "" {
		cfg.SubagentModel = v
	}
	if v := strings.TrimSpace(os.Getenv("KARYA_SUBAGENT_EFFORT")); v != "" {
		cfg.SubagentEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("KARYA_LOCK_AGENT_MODEL")); v != "" {
		cfg.LockAgentModel = strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "on")
	}
	if v := strings.TrimSpace(os.Getenv("KARYA_AUTO_ROUTE_SEARCH")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.AutoRouteSearch = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("KARYA_OUTPUT_DELEGATE_MODEL")); v != "" {
		cfg.OutputDelegateModel = v
	}
	return cfg
}

// resolveSubagentProvider selects the Provider (model + thinking/effort) for a
// subagent or fresh thread according to #56 (a) and (b):
//   - When LockAgentModel is enabled and the agent definition sets ty.Model,
//     ty.Model wins over any call-site model override (stopping Opus leaks).
//   - Otherwise: callModelRef -> ty.Model -> SubagentModel -> coordinator model.
//   - Effort: ty.Effort -> SubagentEffort -> provider's existing Thinking.
func (e *Toolnexus) resolveSubagentProvider(session, callModelRef string, ti *turnInfo, ty subagentType) (Provider, error) {
	cfg := e.routingCfg()
	chosen := strings.TrimSpace(callModelRef)
	if cfg.LockAgentModel && strings.TrimSpace(ty.Model) != "" {
		chosen = strings.TrimSpace(ty.Model)
	} else if chosen == "" {
		if strings.TrimSpace(ty.Model) != "" {
			chosen = strings.TrimSpace(ty.Model)
		} else if cfg.SubagentModel != "" {
			chosen = cfg.SubagentModel
		}
	}

	var p Provider
	if chosen != "" {
		if reg := e.Registry(); reg != nil {
			resolved, err := e.fromRef(reg, chosen)
			if err != nil {
				return Provider{}, err
			}
			p = resolved
		} else {
			p = e.provider
			if ti != nil && ti.p.Model != "" {
				p = ti.p
			}
			p.Model = chosen
			p.Ref = chosen
		}
	} else if ti != nil && ti.p.Model != "" {
		p = ti.p
	} else {
		var err error
		p, err = e.ProviderFor(session)
		if err != nil {
			p = e.provider
		}
	}

	effort := strings.TrimSpace(ty.Effort)
	if effort == "" {
		effort = cfg.SubagentEffort
	}
	if effort != "" {
		p.Thinking = effort
	}
	return p, nil
}

// ---- (c) SubagentStart & SubagentStop lifecycle hooks ---------------------

func (e *Toolnexus) fireSubagentStart(ctx context.Context, session string, p Provider, h TurnHooks, agentID, agentType string) {
	if e.hk == nil || !e.hk.Has(hooks.SubagentStart) {
		return
	}
	e.hk.Fire(ctx, hookCall(hooks.SubagentStart, session, p, h, map[string]any{
		"agent_id":   agentID,
		"agent_type": agentType,
		"model":      p.label(),
		"effort":     p.Thinking,
	}))
}

func (e *Toolnexus) fireSubagentStop(ctx context.Context, session string, p Provider, h TurnHooks, agentID, agentType string, inTok, outTok, toolUses int, dur time.Duration) {
	e.recordAgentUsage(session, agentType, p.label(), inTok, outTok, toolUses, dur.Milliseconds())
	if e.hk == nil || !e.hk.Has(hooks.SubagentStop) {
		return
	}
	e.hk.Fire(ctx, hookCall(hooks.SubagentStop, session, p, h, map[string]any{
		"agent_id":      agentID,
		"agent_type":    agentType,
		"model":         p.label(),
		"effort":        p.Thinking,
		"input_tokens":  inTok,
		"output_tokens": outTok,
		"tokens":        inTok + outTok,
		"tool_uses":     toolUses,
		"duration_ms":   dur.Milliseconds(),
	}))
}

// ---- (g) Per-agent token usage ledger -------------------------------------

// AgentUsageEntry summarizes token and tool usage for one agent type in a session.
type AgentUsageEntry struct {
	Agent        string `json:"agent"`
	Model        string `json:"model,omitempty"`
	Calls        int    `json:"calls"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
	TotalTokens  int    `json:"total_tokens"`
	ToolUses     int    `json:"tool_uses"`
	DurationMs   int64  `json:"duration_ms"`
}

func (e *Toolnexus) recordAgentUsage(session, agentType, model string, inTok, outTok, toolUses int, durMs int64) {
	if session == "" {
		session = "default"
	}
	if agentType == "" {
		agentType = "coordinator"
	}
	e.routing.mu.Lock()
	defer e.routing.mu.Unlock()
	if e.routing.usage == nil {
		e.routing.usage = map[string]map[string]*AgentUsageEntry{}
	}
	sm := e.routing.usage[session]
	if sm == nil {
		sm = map[string]*AgentUsageEntry{}
		e.routing.usage[session] = sm
	}
	ent := sm[agentType]
	if ent == nil {
		ent = &AgentUsageEntry{Agent: agentType}
		sm[agentType] = ent
	}
	if model != "" {
		ent.Model = model
	}
	ent.Calls++
	ent.InputTokens += inTok
	ent.OutputTokens += outTok
	ent.TotalTokens = ent.InputTokens + ent.OutputTokens
	ent.ToolUses += toolUses
	ent.DurationMs += durMs
}

func (e *Toolnexus) agentUsageList(session string) []AgentUsageEntry {
	if session == "" {
		session = "default"
	}
	e.routing.mu.Lock()
	defer e.routing.mu.Unlock()
	sm := e.routing.usage[session]
	out := make([]AgentUsageEntry, 0, len(sm))
	for _, ent := range sm {
		out = append(out, *ent)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Agent < out[j].Agent })
	return out
}

func queryAgentUsage(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	list := e.agentUsageList(session)
	if strings.EqualFold(strings.TrimSpace(arg), "json") {
		b, _ := json.Marshal(list)
		return string(b), nil
	}
	if len(list) == 0 {
		return "no per-agent usage recorded yet", nil
	}
	var b strings.Builder
	b.WriteString("Per-agent usage:\n")
	for _, u := range list {
		fmt.Fprintf(&b, "- %s (%s): calls=%d tokens=%d (%din/%dout) tools=%d duration=%dms\n",
			u.Agent, u.Model, u.Calls, u.TotalTokens, u.InputTokens, u.OutputTokens, u.ToolUses, u.DurationMs)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// ---- (d) PreToolUse delegateTo & (e) Search-chain auto-routing ------------

var searchChainTools = map[string]bool{
	"read": true, "grep": true, "glob": true, "ls": true,
}

func (e *Toolnexus) maybeAutoRouteSearch(ctx context.Context, session string, p Provider, h TurnHooks, ev tn.BeforeToolEvent) *hooks.DelegateSpec {
	// Never recurse from inside a subagent/thread.
	if id, _ := agentIdentityFrom(ctx); id != "" {
		return nil
	}
	cfg := e.routingCfg()
	if cfg.AutoRouteSearch <= 0 {
		return nil
	}
	name, _ := unwrapCall(ev.Name, ev.Args)
	e.routing.mu.Lock()
	if e.routing.searchRun == nil {
		e.routing.searchRun = map[string]int{}
	}
	if !searchChainTools[name] {
		e.routing.searchRun[session] = 0
		e.routing.mu.Unlock()
		return nil
	}
	e.routing.searchRun[session]++
	count := e.routing.searchRun[session]
	if count < cfg.AutoRouteSearch {
		e.routing.mu.Unlock()
		return nil
	}
	e.routing.searchRun[session] = 0
	e.routing.mu.Unlock()

	argsJSON, _ := json.Marshal(ev.Args)
	return &hooks.DelegateSpec{
		Agent:  "explore",
		Model:  cfg.SubagentModel,
		Effort: cfg.SubagentEffort,
		Prompt: fmt.Sprintf("Auto-routed after %d consecutive search/read calls. Perform this %s call (%s) and return a concise summary of the relevant findings.", count, name, string(argsJSON)),
	}
}

// runDelegatedWorker executes a PreToolUse delegateTo (or auto-routed search)
// synchronously on a foreground worker thread so the main agent receives the
// worker's report directly instead of wasting a turn on a refusal.
func (e *Toolnexus) runDelegatedWorker(ctx context.Context, session string, p Provider, h TurnHooks, spec *hooks.DelegateSpec, origEv tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	if spec == nil || strings.TrimSpace(spec.Agent) == "" {
		return nil, nil
	}
	prompt := strings.TrimSpace(spec.Prompt)
	if prompt == "" {
		argsJSON, _ := json.Marshal(origEv.Args)
		prompt = fmt.Sprintf("Handle delegated %s call with args %s and return a concise report.", origEv.Name, string(argsJSON))
	}
	ti, _ := ctx.Value(turnKey{}).(*turnInfo)
	if ti == nil {
		ti = &turnInfo{session: session, p: p, h: h}
	}
	tctx := context.WithValue(ctx, turnKey{}, ti)
	_, agentNames, _ := e.resolveSubagentType("general")
	spawn := e.threadSpawnTool(agentNames)
	args := map[string]any{
		"name":       "delegated-" + spec.Agent,
		"agent":      spec.Agent,
		"background": false,
		"prompt":     prompt,
	}
	if spec.Model != "" {
		args["model"] = spec.Model
	}
	res, err := spawn.Execute(args, &tn.ToolContext{Ctx: tctx, CallID: origEv.ID})
	if err != nil {
		return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: fmt.Sprintf("delegated worker %s failed: %v", spec.Agent, err)}}, nil
	}
	return &tn.ToolOverride{Result: &res}, nil
}

// ---- (f) Rule-based multi-file output delegation (#27 constraints) --------

// isHaikuClass reports whether model names a Haiku-class model (disallowed as
// a multi-file output writer per #27).
func isHaikuClass(model string) bool {
	return strings.Contains(strings.ToLower(model), "haiku")
}

// shouldDelegateOutput checks #27 / #56(f) rules for output delegation:
//   - only multi-file writes (len(files) >= 2)
//   - writer model must be configured and never Haiku-class.
func shouldDelegateOutput(files []string, writerModel string) (bool, string) {
	if len(files) < 2 {
		return false, "single-file write stays on the current model"
	}
	m := strings.TrimSpace(writerModel)
	if m == "" {
		return false, "no outputDelegateModel configured"
	}
	if isHaikuClass(m) {
		return false, "haiku-class models are not allowed for output delegation"
	}
	return true, "multi-file write delegated to " + m
}
