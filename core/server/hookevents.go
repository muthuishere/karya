package server

import (
	"context"
	"fmt"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/worktree"
)

// The hook events that are not part of running one tool call: startup,
// model and config changes, worktrees, watched files, the todo list, and
// the round-level events of a turn. Each fires only when a hook is set for
// it, so an unused event costs nothing.

// fireEvent fires ev outside a turn. p is the zero Provider: these inputs
// carry no tool output a provider key could be in.
func (e *Toolnexus) fireEvent(ctx context.Context, ev hooks.Event, session string, fields map[string]any) hooks.Result {
	if e == nil || e.hk == nil || !e.hk.Has(ev) {
		return hooks.Result{}
	}
	return e.hk.Fire(ctx, hookCall(ev, session, Provider{}, TurnHooks{}, fields))
}

// blocked is the error for an action a hook refused, or nil.
func blocked(ev hooks.Event, r hooks.Result) error {
	if !r.Block {
		return nil
	}
	if r.Reason == "" {
		return fmt.Errorf("a %s hook refused it", ev)
	}
	return fmt.Errorf("a %s hook refused it: %s", ev, r.Reason)
}

// startupHooks fires Setup once for this server and InstructionsLoaded once
// per rules file it read. It runs beside startup, never in its way.
func (e *Toolnexus) startupHooks(rules []loader.RuleSection) {
	ctx := context.Background()
	e.fireEvent(ctx, hooks.Setup, "", map[string]any{"trigger": "startup", "project_dir": e.root})
	for _, r := range rules {
		e.fireEvent(ctx, hooks.InstructionsLoaded, "", map[string]any{
			"file_path": r.Path, "scope": string(r.Scope), "load_reason": "startup"})
	}
}

// roundHooks adds the todo events and the bookkeeping for PostToolBatch to
// a turn's hooks, and returns what to run at the end of every model round
// (nil when no hook wants it): PostToolBatch for a round that ran tools,
// MessageDisplay for a round that wrote text.
func (e *Toolnexus) roundHooks(hk *tn.Hooks, session string, p Provider, h TurnHooks) func(context.Context, tn.AfterRoundEvent) {
	if e.hk == nil {
		return nil
	}
	batch, msg := e.hk.Has(hooks.PostToolBatch), e.hk.Has(hooks.MessageDisplay)
	tasks := e.hk.Has(hooks.TaskCreated) || e.hk.Has(hooks.TaskCompleted)
	if !batch && !msg && !tasks {
		return nil
	}
	var mu sync.Mutex
	var calls []any // this round's finished tool calls
	if batch || tasks {
		prev := hk.AfterTool
		hk.AfterTool = func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
			name, args := unwrapCall(ev.Name, ev.Args)
			if batch {
				mu.Lock()
				calls = append(calls, map[string]any{"tool_name": name, "tool_use_id": ev.ID, "is_error": ev.Result.IsError})
				mu.Unlock()
			}
			if tasks && name == "todowrite" && !ev.Result.IsError {
				e.taskHooks(ctx, session, p, h, args)
			}
			if prev != nil {
				return prev(ctx, ev)
			}
			return nil, nil
		}
	}
	if !batch && !msg {
		return nil
	}
	return func(ctx context.Context, ev tn.AfterRoundEvent) {
		mu.Lock()
		done := calls
		calls = nil
		mu.Unlock()
		if batch && len(done) > 0 {
			e.hk.Fire(ctx, hookCall(hooks.PostToolBatch, session, p, h, map[string]any{"tool_calls": done}))
		}
		if msg && ev.Text != "" {
			e.hk.Fire(ctx, hookCall(hooks.MessageDisplay, session, p, h, map[string]any{"message": ev.Text, "final": ev.Final}))
		}
	}
}

// taskHooks compares a todowrite call with the session's last list: a new
// item fires TaskCreated, an item that became done fires TaskCompleted.
func (e *Toolnexus) taskHooks(ctx context.Context, session string, p Provider, h TurnHooks, args map[string]any) {
	now := map[string]string{}
	var order []string
	for _, t := range todosFrom(args) {
		if _, dup := now[t.Text]; !dup && t.Text != "" {
			order = append(order, t.Text)
		}
		now[t.Text] = t.Status
	}
	e.taskMu.Lock()
	if e.tasks == nil {
		e.tasks = map[string]map[string]string{}
	}
	before := e.tasks[session]
	e.tasks[session] = now
	e.taskMu.Unlock()
	for _, text := range order {
		was, known := before[text]
		if !known {
			e.hk.Fire(ctx, hookCall(hooks.TaskCreated, session, p, h, map[string]any{"task": text, "status": now[text]}))
		}
		if now[text] == "done" && was != "done" {
			e.hk.Fire(ctx, hookCall(hooks.TaskCompleted, session, p, h, map[string]any{"task": text}))
		}
	}
}

// permissionDenied fires PermissionDenied: the user (or the mode) refused a
// tool call. It only tells; the call is already refused.
func (e *Toolnexus) permissionDenied(ctx context.Context, session, mode string, ev tn.BeforeToolEvent, reason string) {
	if e.hk == nil || !e.hk.Has(hooks.PermissionDenied) {
		return
	}
	p, _ := e.ProviderFor(session)
	name, args := unwrapCall(ev.Name, ev.Args)
	e.hk.Fire(ctx, hookCall(hooks.PermissionDenied, session, p, TurnHooks{Mode: mode}, mergeAgentFields(ctx, map[string]any{
		"tool_name": name, "tool_input": args, "tool_use_id": ev.ID, "reason": reason})))
}

// worktreeHooks plugs the dispatcher into the worktree package's seam.
type worktreeHooks struct{ e *Toolnexus }

func (w worktreeHooks) fields(ev worktree.HookEvent) map[string]any {
	return map[string]any{"name": ev.Name, "worktree_path": ev.Path, "branch": ev.Branch, "repo_root": ev.RepoRoot}
}

// WorktreeCreate lets a hook make the worktree itself: its first line of
// plain stdout is the path. A blocking hook refuses the worktree.
func (w worktreeHooks) WorktreeCreate(ctx context.Context, ev worktree.HookEvent) (string, bool, error) {
	r := w.e.fireEvent(ctx, hooks.WorktreeCreate, "", w.fields(ev))
	if err := blocked(hooks.WorktreeCreate, r); err != nil {
		return "", false, err
	}
	if path, _, _ := strings.Cut(strings.TrimSpace(r.Stdout), "\n"); path != "" {
		return path, true, nil
	}
	return "", false, nil
}

func (w worktreeHooks) WorktreeRemove(ctx context.Context, ev worktree.HookEvent) error {
	w.e.fireEvent(ctx, hooks.WorktreeRemove, "", w.fields(ev))
	return nil
}
