package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newRepo makes a throwaway repo with one commit under its own temp parent
// (worktrees are created next to it) and a private registry.
func newRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	repo := filepath.Join(canon(t.TempDir()), "proj")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "README"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "add", "README")
	run(t, repo, "commit", "-q", "-m", "init")
	return repo
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Env = Env(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"#42":                                   "pr-42",
		"pr/7":                                  "pr-7",
		"PR-0012":                               "pr-12",
		"pull/9":                                "pr-9",
		"https://github.com/o/r/pull/123":       "pr-123",
		"https://github.com/o/r/pull/123/files": "pr-123",
		"https://gitlab.com/g/p/-/merge_requests/5": "pr-5",
		"https://github.com/o/My_Repo.git":          "my_repo",
		"Feature/Login Page!":                       "feature-login-page",
		"fix..it.lock":                              "fix.it",
		"-x-":                                       "x",
	} {
		got, err := Normalize(in)
		if err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := Normalize("!!!"); err == nil {
		t.Error("a name with nothing usable must fail")
	}
	g, err := Normalize("")
	if err != nil || Validate(g) != nil || strings.Count(g, "-") != 2 {
		t.Errorf("generated name %q, %v", g, err)
	}
	for _, bad := range []string{"", "-a", ".a", "a..b", "a.lock", "a/b", "a b", strings.Repeat("a", 65)} {
		if Validate(bad) == nil {
			t.Errorf("Validate(%q) accepted", bad)
		}
	}
}

func TestEnvSanitized(t *testing.T) {
	env := Env([]string{"PATH=/bin", "GIT_DIR=/evil", "GIT_WORK_TREE=/x", "GIT_INDEX_FILE=i", "GIT_CONFIG_COUNT=1", "LC_ALL=fr_FR", "GIT_SSH_COMMAND=ssh"})
	got := strings.Join(env, " ")
	for _, gone := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_CONFIG_COUNT", "fr_FR"} {
		if strings.Contains(got, gone) {
			t.Errorf("%s survived: %s", gone, got)
		}
	}
	for _, kept := range []string{"PATH=/bin", "LC_ALL=C", "GIT_SSH_COMMAND=ssh"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%s missing: %s", kept, got)
		}
	}
}

func TestCreateLayoutAndRemove(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	t.Setenv("GIT_DIR", "/nonexistent") // a hostile environment must not redirect git
	w, err := Create(ctx, filepath.Join(repo), "#12")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(repo), "proj-wt-pr-12")
	if w.Path != want || w.Branch != "pr-12" || w.Name != "pr-12" || w.Repo != repo {
		t.Fatalf("got %+v, want path %s", w, want)
	}
	if _, err := os.Stat(filepath.Join(want, "README")); err != nil {
		t.Fatal("worktree not checked out:", err)
	}
	if got, ok := Lookup(filepath.Join(want)); !ok || got.Name != "pr-12" {
		t.Fatal("not registered")
	}
	ch, err := w.Check(ctx)
	if err != nil || ch.Lost() {
		t.Fatalf("fresh worktree: %+v %v", ch, err)
	}
	if err := Bind(w.Path, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := w.Remove(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatal("directory still there")
	}
	if run(t, repo, "branch", "--list", "pr-12") != "" {
		t.Fatal("empty branch should be deleted with the worktree")
	}
	if _, err := CheckResume("s1"); !errors.Is(err, ErrGone) || !strings.HasPrefix(err.Error(), "worktree_gone") {
		t.Fatalf("resume of a session in a removed worktree: %v", err)
	}
	if _, ok := Lookup(want); ok {
		t.Fatal("removed worktree still looked up as live")
	}
	if w, err := CheckResume("unknown"); w != nil || err != nil {
		t.Fatal("a session never in a worktree must resume normally")
	}
}

func TestChangesKeepBranch(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	w, err := Create(ctx, repo, "work")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(w.Path, ".karya", "sessions"), 0o755)
	os.WriteFile(filepath.Join(w.Path, ".karya", "sessions", "s.jsonl"), []byte("{}"), 0o644)
	if ch, err := w.Check(ctx); err != nil || ch.Lost() {
		t.Fatalf("Karya's own .karya/ state counted as changes: %+v %v", ch, err)
	}
	os.WriteFile(filepath.Join(w.Path, "new.txt"), []byte("x"), 0o644)
	if ch, _ := w.Check(ctx); !ch.Dirty {
		t.Fatal("untracked file not seen as dirty")
	}
	run(t, w.Path, "add", "new.txt")
	run(t, w.Path, "commit", "-q", "-m", "x")
	ch, err := w.Check(ctx)
	if err != nil || ch.Dirty || ch.Commits != 1 {
		t.Fatalf("after commit: %+v %v", ch, err)
	}
	if err := w.Remove(ctx, false); err != nil {
		t.Fatal(err)
	}
	if run(t, repo, "branch", "--list", "work") == "" {
		t.Fatal("a branch with commits must survive removal")
	}
}

func TestCollisionFallback(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	a, err := Create(ctx, repo, "feat")
	if err != nil {
		t.Fatal(err)
	}
	// "feat" is checked out in a: the next one falls back to feat-2.
	b, err := Create(ctx, repo, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if a.Branch != "feat" || b.Branch != "feat-2" || !strings.HasSuffix(b.Path, "proj-wt-feat-2") {
		t.Fatalf("a=%s b=%s %s", a.Branch, b.Branch, b.Path)
	}
	// A leftover branch feat-3 is never reused for a numbered name.
	run(t, repo, "branch", "feat-3")
	c, err := Create(ctx, repo, "feat")
	if err != nil || c.Branch != "feat-4" {
		t.Fatalf("c=%+v %v", c, err)
	}
	// An existing branch nobody has checked out is reused under its own name.
	run(t, repo, "branch", "solo")
	d, err := Create(ctx, repo, "solo")
	if err != nil || d.Branch != "solo" {
		t.Fatalf("d=%+v %v", d, err)
	}
	// From inside a worktree the layout still hangs off that checkout.
	if _, err := Create(ctx, a.Path, "inner"); err != nil {
		t.Fatal("create from inside a worktree:", err)
	}
}

func TestStaleRegistrationRetried(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	w, err := Create(ctx, repo, "ghost")
	if err != nil {
		t.Fatal(err)
	}
	// The directory vanishes behind git's back; the branch is still
	// "checked out" there as far as git knows.
	os.RemoveAll(w.Path)
	w2, err := Create(ctx, repo, "ghost")
	if err != nil {
		t.Fatal(err)
	}
	if w2.Path != w.Path {
		t.Fatalf("stale registration should be pruned and the name reused: %s vs %s", w2.Path, w.Path)
	}
}

func TestSymlinkEscapeRefused(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	outside := t.TempDir()
	// .git/worktrees as a symlink pointing outside the repository.
	if err := os.Symlink(outside, filepath.Join(repo, ".git", "worktrees")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, err := Create(ctx, repo, "x"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("symlinked .git/worktrees: %v", err)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatal("git wrote outside the repository")
	}

	// A symlinked .git directory.
	repo2 := newRepo(t)
	real := filepath.Join(filepath.Dir(repo2), "realgit")
	if err := os.Rename(filepath.Join(repo2, ".git"), real); err != nil {
		t.Fatal(err)
	}
	os.Symlink(real, filepath.Join(repo2, ".git"))
	if _, err := Create(ctx, repo2, "x"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("symlinked .git: %v", err)
	}
}

type fakeHooks struct {
	path    string
	handled bool
	removed []string
}

func (f *fakeHooks) WorktreeCreate(_ context.Context, ev HookEvent) (string, bool, error) {
	return f.path, f.handled, nil
}
func (f *fakeHooks) WorktreeRemove(_ context.Context, ev HookEvent) error {
	f.removed = append(f.removed, ev.Name+"@"+ev.Path)
	return nil
}

func withHooks(t *testing.T, h HookRunner) {
	old := Hooks
	Hooks = h
	t.Cleanup(func() { Hooks = old })
}

func TestNotRepoNeedsHook(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := canon(t.TempDir())
	if _, err := Create(context.Background(), dir, "x"); !errors.Is(err, ErrNotRepo) {
		t.Fatalf("outside git: %v", err)
	}
	made := canon(t.TempDir())
	h := &fakeHooks{path: made, handled: true}
	withHooks(t, h)
	w, err := Create(context.Background(), dir, "x")
	if err != nil || w.Path != made || !w.Hook {
		t.Fatalf("hook path: %+v %v", w, err)
	}
	if err := w.Remove(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(made); err != nil {
		t.Fatal("Karya removed a hook-made worktree; the hook owns it")
	}
	if len(h.removed) != 1 || h.removed[0] != "x@"+made {
		t.Fatalf("WorktreeRemove fired %v", h.removed)
	}
}

func TestHookPathScreened(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := canon(t.TempDir())
	sub := filepath.Join(dir, "a")
	os.Mkdir(sub, 0o755)
	link := filepath.Join(canon(t.TempDir()), "ln")
	os.Symlink(canon(t.TempDir()), link)
	for name, p := range map[string]string{
		"relative":     "wt",
		"dot-dot":      dir + "/a/../a",
		"missing":      filepath.Join(dir, "nope"),
		"symlink":      link,
		"cwd itself":   sub,
		"cwd parent":   dir,
		"filesystem /": string(filepath.Separator),
	} {
		withHooks(t, &fakeHooks{path: p, handled: true})
		if _, err := Create(context.Background(), sub, "x"); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%s (%s): %v", name, p, err)
		}
	}
}

func TestReap(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour)
	mk := func(name string) *Worktree {
		w, err := Create(ctx, repo, name)
		if err != nil {
			t.Fatal(err)
		}
		w.Used = old.UTC()
		Register(w)
		os.Chtimes(w.Path, old, old)
		return w
	}
	clean, dirty, locked, busy, fresh := mk("clean"), mk("dirty"), mk("locked"), mk("busy"), mk("fresh")
	os.WriteFile(filepath.Join(dirty.Path, "f"), []byte("x"), 0o644)
	os.Chtimes(dirty.Path, old, old)
	run(t, repo, "worktree", "lock", locked.Path)
	fresh.Used = time.Now().UTC()
	Register(fresh)
	gone := mk("gone")
	Bind(gone.Path, "sess-gone")
	os.RemoveAll(gone.Path)

	removed, err := Reap(ctx, 24*time.Hour, func(p string) bool { return p == busy.Path })
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != clean.Path {
		t.Fatalf("reaped %v, want only %s", removed, clean.Path)
	}
	for _, w := range []*Worktree{dirty, locked, busy, fresh} {
		if _, err := os.Stat(w.Path); err != nil {
			t.Errorf("%s reaped", w.Name)
		}
	}
	if _, err := CheckResume("sess-gone"); !errors.Is(err, ErrGone) {
		t.Fatal("vanished worktree not marked removed:", err)
	}
}
