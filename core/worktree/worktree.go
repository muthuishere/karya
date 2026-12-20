package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Worktree is one session worktree, as registered on this machine.
type Worktree struct {
	Name   string `json:"name"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path"`
	Repo   string `json:"repo,omitempty"` // main checkout's top level ("" for a hook-made worktree outside git)
	Base   string `json:"base,omitempty"` // commit the branch started from
	// Hook means a WorktreeCreate hook made it: Karya never runs git
	// worktree commands on it, it only fires WorktreeRemove.
	Hook     bool      `json:"hook,omitempty"`
	Created  time.Time `json:"created"`
	Used     time.Time `json:"used"`
	Sessions []string  `json:"sessions,omitempty"`
	// Removed is set when the directory was removed but sessions were bound
	// to it, so resuming one of them can say worktree_gone.
	Removed time.Time `json:"removed,omitzero"`
}

// ErrNotRepo is returned for --worktree outside a git repository when no
// WorktreeCreate hook made the worktree.
var ErrNotRepo = errors.New("--worktree needs a git repository (or a WorktreeCreate hook that creates the worktree and prints its path)")

// ErrUnsafe is wrapped by refusals to create a worktree where git (or a
// hook) could write outside the places Karya means to.
var ErrUnsafe = errors.New("worktree: refused")

// maxTries bounds the numbered-name fallback (name, name-2 … name-9).
const maxTries = 9

// Create makes the worktree for raw (what followed --worktree) from cwd and
// registers it. The WorktreeCreate hook gets the first chance; otherwise
// git creates <repo-parent>/<repo>-wt-<name> on a new branch <name> from
// HEAD (an existing branch of that name that no worktree has checked out is
// reused). A name that is taken falls back to name-2, name-3, ...
func Create(ctx context.Context, cwd, raw string) (*Worktree, error) {
	name, err := Normalize(raw)
	if err != nil {
		return nil, err
	}
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	repo, gerr := topLevel(ctx, cwd)

	path, handled, err := Hooks.WorktreeCreate(ctx, HookEvent{Event: "WorktreeCreate", Name: name, RepoRoot: repo, Cwd: cwd})
	if err != nil {
		return nil, fmt.Errorf("WorktreeCreate hook: %w", err)
	}
	now := time.Now().UTC()
	if handled {
		if err := checkHookPath(path, cwd, repo); err != nil {
			return nil, err
		}
		w := &Worktree{Name: name, Path: path, Repo: repo, Hook: true, Created: now, Used: now}
		return w, Register(w)
	}
	if gerr != nil {
		return nil, ErrNotRepo
	}
	if err := checkGitDir(ctx, repo); err != nil {
		return nil, err
	}
	base, err := git(ctx, repo, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, fmt.Errorf("--worktree: the repository has no commit to branch from: %w", err)
	}
	parent, stem := filepath.Dir(repo), filepath.Base(repo)

	var last error
	pruned := false
	for i := 1; i <= maxTries; i++ {
		n := name
		if i > 1 {
			n = name + "-" + strconv.Itoa(i)
		}
		path := filepath.Join(parent, stem+"-wt-"+n)
		if _, err := os.Lstat(path); err == nil {
			last = fmt.Errorf("%s already exists", path)
			continue
		}
		args := []string{"worktree", "add", "-b", n, path, base}
		if branchExists(ctx, repo, n) {
			if i > 1 {
				last = fmt.Errorf("branch %s already exists, so the numbered name could not be used", n)
				continue
			}
			args = []string{"worktree", "add", path, n}
		}
		_, err := git(ctx, repo, args...)
		if err != nil && !pruned && registeredStale(err) {
			pruned = true // a registration whose directory is gone: drop it and retry
			_, _ = git(ctx, repo, "worktree", "prune")
			_, err = git(ctx, repo, args...)
		}
		if err != nil {
			if taken(err) {
				last = fmt.Errorf("branch %s is in use (%v)", n, err)
				continue
			}
			return nil, fmt.Errorf("git worktree add: %w", err)
		}
		w := &Worktree{Name: n, Branch: n, Path: path, Repo: repo, Base: base, Created: now, Used: now}
		if args[2] != "-b" { // reused branch: its own tip is the base
			if tip, err := git(ctx, path, "rev-parse", "HEAD"); err == nil {
				w.Base = tip
			}
		}
		return w, Register(w)
	}
	return nil, fmt.Errorf("--worktree %s: no free name after %d tries: %w", name, maxTries, last)
}

// Changes is what would be lost by removing a worktree.
type Changes struct {
	Dirty   bool // uncommitted or untracked files
	Commits int  // commits on the branch since Base
}

// Lost reports whether removing the worktree would lose anything.
func (c Changes) Lost() bool { return c.Dirty || c.Commits > 0 }

// Check inspects the worktree. An error means it could not tell (not a git
// worktree, git missing): callers must then keep it.
func (w *Worktree) Check(ctx context.Context) (Changes, error) {
	var c Changes
	// .karya/ is the session's own state (transcripts, settings), not work.
	st, err := git(ctx, w.Path, "status", "--porcelain", "--untracked-files=normal", "--", ".", ":(exclude).karya")
	if err != nil {
		return c, err
	}
	c.Dirty = st != ""
	if w.Base != "" {
		n, err := git(ctx, w.Path, "rev-list", "--count", w.Base+"..HEAD")
		if err != nil {
			return c, err
		}
		c.Commits, _ = strconv.Atoi(n)
	}
	return c, nil
}

// Remove deletes the worktree and fires WorktreeRemove. A git worktree is
// removed with `git worktree remove` (force discards local changes); its
// branch is deleted only when it holds no commits beyond Base. A hook-made
// worktree is left to the hook. The registration is dropped (or marked
// removed when sessions are bound to it).
func (w *Worktree) Remove(ctx context.Context, force bool) error {
	if !w.Hook {
		ch, cerr := w.Check(ctx)
		args := []string{"worktree", "remove"}
		if force || cerr == nil && !ch.Dirty { // nothing but .karya/ untracked: git alone would refuse

			args = append(args, "--force")
		}
		if _, err := git(ctx, w.Repo, append(args, w.Path)...); err != nil {
			return fmt.Errorf("git worktree remove: %w", err)
		}
		if cerr == nil && ch.Commits == 0 && w.Branch != "" {
			_, _ = git(ctx, w.Repo, "branch", "-D", w.Branch)
		}
	}
	herr := Hooks.WorktreeRemove(ctx, HookEvent{Event: "WorktreeRemove", Name: w.Name, Path: w.Path, Branch: w.Branch, RepoRoot: w.Repo, Cwd: w.Repo})
	if err := markRemoved(w.Path); err != nil {
		return err
	}
	if herr != nil {
		return fmt.Errorf("WorktreeRemove hook: %w", herr)
	}
	return nil
}

// locked reports whether git has the worktree locked (`git worktree lock`).
func (w *Worktree) locked(ctx context.Context) bool {
	out, err := git(ctx, w.Repo, "worktree", "list", "--porcelain")
	if err != nil {
		return true // can't tell: treat as locked, never reap
	}
	want := canon(w.Path)
	in := false
	for _, l := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok {
			in = canon(p) == want
		} else if in && (l == "locked" || strings.HasPrefix(l, "locked ")) {
			return true
		}
	}
	return false
}

// topLevel is the repository's top level for dir, symlinks resolved.
func topLevel(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return canon(filepath.FromSlash(out)), nil
}

// checkGitDir refuses a repository whose git metadata could make `git
// worktree add` write outside it: a symlinked .git, a .git directory whose
// common dir lives elsewhere, or a symlinked or non-directory
// <common>/worktrees.
func checkGitDir(ctx context.Context, repo string) error {
	dotgit := filepath.Join(repo, ".git")
	fi, err := os.Lstat(dotgit)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrUnsafe, dotgit, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink; git could write worktree metadata outside the repository", ErrUnsafe, dotgit)
	}
	if !fi.IsDir() && !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a directory or gitlink file", ErrUnsafe, dotgit)
	}
	common, err := git(ctx, repo, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	common = filepath.FromSlash(common)
	if !filepath.IsAbs(common) {
		common = filepath.Join(repo, common)
	}
	if ci, err := os.Lstat(common); err != nil || ci.Mode()&os.ModeSymlink != 0 || !ci.IsDir() {
		return fmt.Errorf("%w: git common dir %s is missing, a symlink or not a directory", ErrUnsafe, common)
	}
	if fi.IsDir() && canon(common) != canon(dotgit) {
		return fmt.Errorf("%w: %s points its common dir at %s", ErrUnsafe, dotgit, common)
	}
	wt := filepath.Join(common, "worktrees")
	if wi, err := os.Lstat(wt); err == nil && (wi.Mode()&os.ModeSymlink != 0 || !wi.IsDir()) {
		return fmt.Errorf("%w: %s is a symlink or not a directory; git could write outside the repository", ErrUnsafe, wt)
	}
	return nil
}

// checkHookPath screens the path a WorktreeCreate hook printed: absolute,
// already clean (no "." or ".." parts), an existing directory, not itself a
// symlink, and neither the cwd, the repo root nor an ancestor of either.
func checkHookPath(p, cwd, repo string) error {
	if p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("%w: WorktreeCreate hook path %q must be absolute and clean", ErrUnsafe, p)
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == "." || part == ".." {
			return fmt.Errorf("%w: WorktreeCreate hook path %q has dot segments", ErrUnsafe, p)
		}
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("%w: WorktreeCreate hook path %q: %v", ErrUnsafe, p, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%w: WorktreeCreate hook path %q is a symlink or not a directory", ErrUnsafe, p)
	}
	rp := canon(p)
	for _, d := range []string{cwd, repo} {
		if d == "" {
			continue
		}
		if within(canon(d), rp) {
			return fmt.Errorf("%w: WorktreeCreate hook path %q is %s or one of its parents", ErrUnsafe, p, d)
		}
	}
	return nil
}

// within reports whether p is dir or inside it.
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// canon resolves symlinks where it can (macOS temp dirs live behind /var).
func canon(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(r)
	}
	return filepath.Clean(p)
}

func branchExists(ctx context.Context, repo, b string) bool {
	_, err := git(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+b)
	return err == nil
}

// registeredStale matches git's "missing but already registered worktree".
func registeredStale(err error) bool {
	s := err.Error()
	return strings.Contains(s, "already registered")
}

// taken matches git's refusals that a different name would avoid.
func taken(err error) bool {
	s := err.Error()
	return strings.Contains(s, "already checked out") || strings.Contains(s, "already used by worktree") ||
		strings.Contains(s, "already exists")
}

// git runs git in dir with a sanitized environment and returns trimmed
// stdout; the error carries stderr.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = Env(os.Environ())
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(out.String()), nil
}

// Env is env with every variable that redirects git (repository, index,
// object store, config injection) removed and a fixed C locale, so git's
// messages are parseable and it acts on the directory given, nothing else.
func Env(env []string) []string {
	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case k == "GIT_EXEC_PATH" || k == "GIT_SSH" || k == "GIT_SSH_COMMAND" || k == "GIT_ASKPASS":
			out = append(out, kv) // how git runs, not where it writes
		case strings.HasPrefix(k, "GIT_"), k == "LC_ALL", k == "LANG", k == "LANGUAGE":
		default:
			out = append(out, kv)
		}
	}
	return append(out, "LC_ALL=C", "LANG=C", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
}
