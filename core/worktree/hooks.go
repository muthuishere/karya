package worktree

import "context"

// HookEvent is what the WorktreeCreate and WorktreeRemove lifecycle hooks
// receive (the dispatcher adds session_id, cwd and hook_event_name).
type HookEvent struct {
	Event    string `json:"hook_event_name"` // "WorktreeCreate" or "WorktreeRemove"
	Name     string `json:"name"`            // the validated worktree name
	Path     string `json:"worktree_path,omitempty"`
	Branch   string `json:"branch,omitempty"`
	RepoRoot string `json:"repo_root,omitempty"` // empty outside a git repo
	Cwd      string `json:"cwd"`
}

// HookRunner fires the worktree lifecycle hooks.
//
// WorktreeCreate runs before Karya touches git. A hook that creates the
// worktree itself answers handled=true and the absolute path it made; Karya
// then screens that path (absolute, no "." or ".." parts, not a symlink, not
// an ancestor of the cwd or repo root) and uses it instead of `git worktree
// add`. This is also how --worktree works outside a git repository.
//
// WorktreeRemove fires after a worktree is removed (for a hook-made
// worktree, instead of removing it: the hook owns it).
type HookRunner interface {
	WorktreeCreate(ctx context.Context, ev HookEvent) (path string, handled bool, err error)
	WorktreeRemove(ctx context.Context, ev HookEvent) error
}

// Hooks is the seam the hook dispatcher plugs into. The default fires
// nothing.
var Hooks HookRunner = NoHooks{}

// NoHooks is the no-op HookRunner.
type NoHooks struct{}

func (NoHooks) WorktreeCreate(context.Context, HookEvent) (string, bool, error) {
	return "", false, nil
}
func (NoHooks) WorktreeRemove(context.Context, HookEvent) error { return nil }
