# Spec: Worktree Sessions

Status: draft · Owner: core/server · Reference design: leading CLI agent runtime (RE-derived)

## Goal
Run a session in an isolated git worktree created at launch, optionally inside a tmux session
with a dev-server layout, with lifecycle cleanup on exit.

## Flags
- `--worktree [name]` — requires a git repo, OR a `WorktreeCreate` hook that returns the path
  ("Can only use --worktree in a git repository… Configure a WorktreeCreate hook").
- `--tmux` — requires `--worktree`, requires tmux installed, unsupported on Windows.

## Creation
- Default name: `pr-<number>` for PR branches, else generated id. URL/PR-ref-looking names are
  slug-normalized.
- Directory: `<repo_parent>/<repo>-wt-<branch>` style; branch = validated worktree name.
- `git worktree add` runs with sanitized env (`LC_ALL=C`); refuse paths that git could write
  outside the repo via symlinked/special `.git` entries.
- Hook-based creation: a `WorktreeCreate` hook may emit a dot-free absolute path; screen ancestry
  and symlinks against the cwd and repo root.
- Failure modes: branch already checked out elsewhere → numbered-name fallback with clear error
  ("branch X already exists, so the numbered name could not be used"); stale registration cleanup
  (deregister + retry).
- Registration: worktrees are registered per machine so resume can validate existence.

## tmux layout
Session name from the worktree. If a dev-server is detected (package.json scripts):
```
tmux new-session -d -s <name> -c <wt> -- karya …
tmux split-window -h  → dev server watch
tmux split-window -v  → dev server start
tmux select-pane :0.0 ; switch-client | attach-session
```
Plain path: `new-session -A -s <name> -c <cwd> -- karya …`.
Terminal launches support Terminal.app/Ghostty/Alacritty/kitty/WezTerm/gnome-terminal/konsole/
Windows Terminal arg patterns.

## Lifecycle
- On exit: restore original cwd (fallback if launch dir vanished); remove or keep the worktree
  after a commit/changes check; prompt if dirty.
- Reap stale worktrees (old mtime, clean tree, not locked).
- Resume of a session bound to a removed worktree aborts with `worktree_gone`.
- Events: `WorktreeCreate` / `WorktreeRemove` hooks fire on lifecycle transitions.
- Status-line payload exposes `workspace.git_worktree` and the `--worktree` name.

## Acceptance
- Create/list/remove worktrees under the documented layout; branch collision fallback;
  symlink-escape refusal; resume-abort on missing worktree; tmux layout matches spec when
  dev scripts exist; non-tmux path works without tmux installed.

## Implementation (issue #8)
- `core/worktree` (stdlib + portfile only; the terminal links it): naming (`Normalize`,
  `Validate`, `Generate`), `Create`, `Check`/`Remove`, the per-machine registry
  `<RuntimeDir>/worktrees.json` (`Register`, `Bind`, `Lookup`, `CheckResume` → `worktree_gone`),
  `Reap`, and the sanitized git env (`Env`). `.karya/` (session state) never counts as changes.
- Hook seam: `worktree.Hooks` (`HookRunner`: `WorktreeCreate` may return `handled=true` + a path,
  which is screened; `WorktreeRemove` fires after removal). Default `NoHooks`; the hook
  dispatcher plugs in here.
- `term/internal/tui`: `--worktree [name]` / `--tmux` parsing, resume redirect/abort, exit
  keep/remove prompt, tmux plan (`tmux.go`, runner Unix-only), footer tag via
  `ui.Config.Worktree` (the custom status-line payload of session-ux maps it to
  `workspace.git_worktree` and the worktree name).
- Not done: launching a new terminal-emulator window (Terminal.app/Ghostty/… arg patterns);
  fetching the PR head for `pr-N` (the branch starts from HEAD); `--worktree` in `-p` mode.
