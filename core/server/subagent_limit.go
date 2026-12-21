package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"
)

// A sub-agent has a limit of rounds (model calls that may use tools), and its
// history is not compacted, so its context can fill up. ToolNexus ends a run
// at its limit with nothing but "hit maxTurns": the work was paid for and the
// main agent learns none of it. So the sub-agent is asked for its report
// before either end is reached, and gets no more tools from then on. One that
// goes on calling tools is stopped, and what it said along the way is handed
// over instead.

// childReportCalls is how many calls past its limit a sub-agent has for the
// report: the second is for a model that answers the first with a tool call.
const childReportCalls = 2

// defaultChildTurns is a sub-agent's limit when nothing else is set: lower than
// the main agent's, because several can run at once and their history, which every
// round sends again, is not compacted.
const defaultChildTurns = 25

// childMaxTurns is how many rounds a sub-agent of type ty may work: the
// type's own max_turns, else KARYA_SUBAGENT_MAX_TURNS, else 25, or the main
// agent's limit when that is lower.
func (e *Toolnexus) childMaxTurns(ty subagentType) int {
	if ty.MaxTurns > 0 {
		return ty.MaxTurns
	}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("KARYA_SUBAGENT_MAX_TURNS"))); err == nil && n > 0 {
		return n
	}
	return min(defaultChildTurns, e.maxTurnsFor(""))
}

// childRun is one sub-agent run and its limits.
type childRun struct {
	limit int // rounds before the report; 0 = none
	full  int // context tokens before the report; 0 = none

	mu     sync.Mutex
	asked  int    // report requests made
	why    string // what was reached, for the main agent
	seen   int    // the newest call's context, as reported
	calls  bool   // the newest reply still wanted tools
	gaveUp bool
	notes  []string // the replies' text, in order
}

type childRunKey struct{}

// limitChild puts the calling run's limits on a sub-agent that will run on p.
func limitChild(o agents.Options, tc *tn.ToolContext, p Provider) agents.Options {
	if tc == nil || tc.Ctx == nil {
		return o
	}
	if run, _ := tc.Ctx.Value(childRunKey{}).(*childRun); run != nil {
		run.full = compactAt(p)
		o.Hooks = run.limitHooks(o.Hooks)
	}
	return o
}

// limitHooks is h with the run's limits in front.
func (r *childRun) limitHooks(h *tn.Hooks) *tn.Hooks {
	var in tn.Hooks
	if h != nil {
		in = *h
	}
	out := in
	out.BeforeLLM = func(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
		var ov *tn.LLMOverride
		if in.BeforeLLM != nil {
			var err error
			if ov, err = in.BeforeLLM(ctx, ev); err != nil {
				return ov, err
			}
		}
		msgs := ev.Messages
		if ov != nil && ov.Messages != nil {
			msgs = ov.Messages
		}
		ask, err := r.next(ev.Turn, msgs)
		if ask == "" || err != nil {
			return ov, err
		}
		var next tn.LLMOverride
		if ov != nil {
			next = *ov
		}
		next.Messages = append(append([]any(nil), msgs...), map[string]any{"role": "user", "content": ask})
		return &next, nil
	}
	out.AfterLLM = func(ctx context.Context, ev tn.AfterLLMEvent) error {
		r.reply(ev.Response)
		if in.AfterLLM != nil {
			return in.AfterLLM(ctx, ev)
		}
		return nil
	}
	out.BeforeTool = func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		if r.reporting() {
			return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: "not run: your work has ended. Reply with your final report as text, with no tool call."}}, nil
		}
		if in.BeforeTool != nil {
			return in.BeforeTool(ctx, ev)
		}
		return nil, nil
	}
	out.AfterTool = func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
		if r.reporting() || in.AfterTool == nil { // a refused call: nothing ran
			return nil, nil
		}
		return in.AfterTool(ctx, ev)
	}
	out.AfterRound = func(ctx context.Context, ev tn.AfterRoundEvent) (*tn.RoundInjection, error) {
		if in.AfterRound == nil {
			return nil, nil
		}
		return in.AfterRound(context.WithValue(ctx, childRunKey{}, r), ev) // taskRound asks whether the report is due
	}
	return &out
}

// next is the request for the report to add before the call of round turn
// (from 0), or "" while there is work left to do.
func (r *childRun) next(turn int, msgs []any) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asked == 0 {
		switch {
		case r.limit > 0 && turn >= r.limit:
			r.why = fmt.Sprintf("its limit of %d rounds", r.limit)
		case r.full > 0 && max(r.seen, estimateTokens(msgs)) >= r.full:
			r.why = "a nearly full context"
		default:
			return "", nil
		}
	}
	if r.asked >= childReportCalls {
		r.gaveUp = true
		return "", errors.New("the sub-agent did not write its report")
	}
	r.asked++
	return "Your work ends here (" + strings.Replace(r.why, "its ", "your ", 1) + "), and no more tools are run. Write your final report now, from what you have: what you found or changed, with exact paths, identifiers and numbers, and what is left to do. Say plainly what you did not get to check.", nil
}

func (r *childRun) reply(resp map[string]any) {
	txt := respText(resp)
	uo, _ := resp["usage"].(map[string]any)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = respCalls(resp)
	r.seen = contextOf(uo)
	if txt != "" {
		r.notes = append(r.notes, txt)
	}
}

func (r *childRun) reporting() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.asked > 0
}

// finish is the run's result for the main agent: as it is when the sub-agent
// ended by itself, else with a line that says what it ran into.
func (r *childRun) finish(res tn.ToolResult) tn.ToolResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asked == 0 {
		return res
	}
	if !r.calls && !r.gaveUp {
		if !res.IsError { // else the provider failed or the turn was cancelled: that is the reason
			res.Output += "\n\n[The sub-agent was stopped at " + r.why + "; this report is what it had by then.]"
		}
		return res
	}
	res.IsError = true
	res.Output = "The sub-agent was stopped at " + r.why + ", without a final report."
	if len(r.notes) > 0 {
		res.Output += " What it said along the way:\n\n" + strings.Join(r.notes, "\n\n")
	}
	return res
}

// respCalls reports whether a raw model response (OpenAI chat or Anthropic
// messages shape) calls a tool.
func respCalls(r map[string]any) bool {
	if cs, _ := r["choices"].([]any); len(cs) > 0 {
		c, _ := cs[0].(map[string]any)
		msg, _ := c["message"].(map[string]any)
		calls, _ := msg["tool_calls"].([]any)
		return len(calls) > 0
	}
	parts, _ := r["content"].([]any)
	for _, p := range parts {
		if pm, _ := p.(map[string]any); pm["type"] == "tool_use" {
			return true
		}
	}
	return false
}
