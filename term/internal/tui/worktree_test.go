package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/worktree"
)

func TestSplitWorktreeFlags(t *testing.T) {
	for _, c := range []struct {
		in   []string
		rest []string
		want wtFlags
	}{
		{[]string{"--worktree"}, []string{}, wtFlags{on: true}},
		{[]string{"--worktree", "pr-3", "--bypass"}, []string{"--bypass"}, wtFlags{on: true, name: "pr-3"}},
		{[]string{"--worktree", "--tmux", "--bypass"}, []string{"--bypass"}, wtFlags{on: true, tmux: true}},
		{[]string{"-worktree=#9", "-model", "x"}, []string{"-model", "x"}, wtFlags{on: true, name: "#9"}},
		{[]string{"--bypass", "--", "--worktree"}, []string{"--bypass", "--", "--worktree"}, wtFlags{}},
	} {
		rest, f := splitWorktreeFlags(c.in)
		if !reflect.DeepEqual(rest, c.rest) || f != c.want {
			t.Errorf("%v → %v %+v; want %v %+v", c.in, rest, f, c.rest, c.want)
		}
	}
}

func TestCheckTmux(t *testing.T) {
	if err := checkTmux(wtFlags{tmux: true}); err == nil || !strings.Contains(err.Error(), "--worktree") {
		t.Fatalf("--tmux alone: %v", err)
	}
	old := tmuxBin
	tmuxBin = []string{"karya-no-such-tmux"}
	defer func() { tmuxBin = old }()
	if err := checkTmux(wtFlags{on: true, tmux: true}); err == nil {
		t.Fatal("missing tmux accepted")
	}
	if err := checkTmux(wtFlags{on: true}); err != nil {
		t.Fatal("no --tmux must not need tmux:", err)
	}
}

func TestTmuxPlanDevLayout(t *testing.T) {
	dev := &devServer{Watch: []string{"npm", "run", "watch"}, Start: []string{"npm", "run", "dev"}}
	got := tmuxPlan("p-wt-x", "/w", []string{"karya", "--bypass"}, []string{"KARYA_WORKTREE=/w"}, dev, false)
	want := [][]string{
		{"new-session", "-d", "-s", "p-wt-x", "-c", "/w", "-e", "KARYA_WORKTREE=/w", "--", "karya", "--bypass"},
		{"split-window", "-h", "-t", "p-wt-x:", "-c", "/w", "--", "npm", "run", "watch"},
		{"split-window", "-v", "-t", "p-wt-x:", "-c", "/w", "--", "npm", "run", "dev"},
		{"select-pane", "-t", "p-wt-x:.{top-left}"},
		{"attach-session", "-t", "p-wt-x"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	in := tmuxPlan("s", "/w", []string{"karya"}, nil, dev, true)
	if last := in[len(in)-1]; last[0] != "switch-client" {
		t.Fatalf("inside tmux must switch the client: %q", last)
	}
	plain := tmuxPlan("s", "/w", []string{"karya"}, nil, nil, false)
	if !reflect.DeepEqual(plain, [][]string{{"new-session", "-A", "-s", "s", "-c", "/w", "--", "karya"}}) {
		t.Fatalf("plain: %q", plain)
	}
	only := tmuxPlan("s", "/w", []string{"karya"}, nil, &devServer{Start: []string{"pnpm", "run", "start"}}, false)
	if len(only) != 4 || only[1][1] != "-h" {
		t.Fatalf("server only: %q", only)
	}
}

func TestDetectDev(t *testing.T) {
	dir := t.TempDir()
	if _, ok := detectDev(dir); ok {
		t.Fatal("no package.json")
	}
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"start":"node s","build:watch":"tsc -w","test":"x"}}`), 0o644)
	os.WriteFile(filepath.Join(dir, "pnpm-lock.yaml"), nil, 0o644)
	d, ok := detectDev(dir)
	if !ok || !reflect.DeepEqual(d.Start, []string{"pnpm", "run", "start"}) || !reflect.DeepEqual(d.Watch, []string{"pnpm", "run", "build:watch"}) {
		t.Fatalf("%+v %v", d, ok)
	}
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"test":"x"}}`), 0o644)
	if _, ok := detectDev(dir); ok {
		t.Fatal("no dev scripts")
	}
}

func TestTmuxSessionName(t *testing.T) {
	if got := tmuxSessionName("/a/my.app-wt-v1.2"); got != "my_app-wt-v1_2" {
		t.Fatal(got)
	}
}

// gitRepo is a throwaway repo with one commit and a private registry.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	base, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(base, "proj")
	os.Mkdir(repo, 0o755)
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644)
	g(t, repo, "init", "-q")
	g(t, repo, "add", ".")
	g(t, repo, "commit", "-q", "-m", "init")
	return repo
}

func g(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Env = worktree.Env(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestSetupAndFinishWorktree(t *testing.T) {
	repo := gitRepo(t)
	t.Chdir(repo)
	ctx := context.Background()

	// Clean session: removed on exit, cwd back to the launch dir.
	w, err := setupWorktree(ctx, wtFlags{on: true, name: "clean"}, repo, "")
	if err != nil {
		t.Fatal(err)
	}
	if cwd, _ := os.Getwd(); cwd != w.Path {
		t.Fatalf("cwd %s, want the worktree %s", cwd, w.Path)
	}
	worktree.Bind(w.Path, "sess-1")
	var out bytes.Buffer
	if !finishWorktree(ctx, w, repo, strings.NewReader(""), &out, true) {
		t.Fatalf("clean worktree kept: %s", out.String())
	}
	if cwd, _ := os.Getwd(); cwd != repo {
		t.Fatalf("cwd %s not restored to %s", cwd, repo)
	}
	// Resuming its session now aborts with worktree_gone.
	if _, err := setupWorktree(ctx, wtFlags{}, repo, "sess-1"); !errors.Is(err, worktree.ErrGone) || !strings.Contains(err.Error(), "worktree_gone") {
		t.Fatalf("resume: %v", err)
	}

	// Commits: kept without asking.
	w, _ = setupWorktree(ctx, wtFlags{on: true, name: "committed"}, repo, "")
	os.WriteFile(filepath.Join(w.Path, "b.txt"), []byte("b"), 0o644)
	g(t, w.Path, "add", "b.txt")
	g(t, w.Path, "commit", "-q", "-m", "b")
	out.Reset()
	if finishWorktree(ctx, w, repo, strings.NewReader("y\n"), &out, true) || !strings.Contains(out.String(), "1 new commit") {
		t.Fatalf("committed worktree: %s", out.String())
	}

	// Dirty: asks; "no" (and non-interactive) keeps, "y" removes.
	w, _ = setupWorktree(ctx, wtFlags{on: true, name: "dirty"}, repo, "")
	os.WriteFile(filepath.Join(w.Path, "a.txt"), []byte("changed"), 0o644)
	out.Reset()
	if finishWorktree(ctx, w, repo, strings.NewReader("\n"), &out, true) || !strings.Contains(out.String(), "uncommitted changes") {
		t.Fatalf("dirty, answered no: %s", out.String())
	}
	if finishWorktree(ctx, w, repo, nil, &out, false) {
		t.Fatal("non-interactive removed a dirty worktree")
	}
	if !finishWorktree(ctx, w, repo, strings.NewReader("y\n"), &out, true) {
		t.Fatalf("dirty, answered yes: %s", out.String())
	}
	if _, err := os.Stat(w.Path); !os.IsNotExist(err) {
		t.Fatal("still on disk")
	}

	// A vanished launch directory falls back to home.
	gone := filepath.Join(t.TempDir(), "gone")
	w, _ = setupWorktree(ctx, wtFlags{on: true, name: "x"}, repo, "")
	finishWorktree(ctx, w, gone, nil, &out, false)
	if home, _ := os.UserHomeDir(); home != "" {
		if cwd, _ := os.Getwd(); cwd != home {
			if r, _ := filepath.EvalSymlinks(home); cwd != r {
				t.Fatalf("cwd %s, want home", cwd)
			}
		}
	}
}

func TestSetupAdoptsAndResumes(t *testing.T) {
	repo := gitRepo(t)
	t.Chdir(repo)
	ctx := context.Background()
	w, err := worktree.Create(ctx, repo, "adopt")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(adoptEnv, w.Path)
	got, err := setupWorktree(ctx, wtFlags{}, repo, "")
	if err != nil || got == nil || got.Path != w.Path {
		t.Fatalf("adopt: %+v %v", got, err)
	}
	if os.Getenv(adoptEnv) != "" {
		t.Fatal("adopt marker must not leak to children")
	}
	worktree.Bind(w.Path, "sess-a")
	t.Chdir(repo)
	got, err = setupWorktree(ctx, wtFlags{}, repo, "sess-a")
	if err != nil || got == nil || got.Path != w.Path {
		t.Fatalf("resume goes back to the worktree: %+v %v", got, err)
	}
	if got, err := setupWorktree(ctx, wtFlags{}, repo, "other"); got != nil || err != nil {
		t.Fatal("unrelated resume touched worktrees")
	}
	t.Chdir(t.TempDir())
	if _, err := setupWorktree(ctx, wtFlags{on: true}, mustWd(t), ""); !errors.Is(err, worktree.ErrNotRepo) {
		t.Fatalf("outside git: %v", err)
	}
}

func mustWd(t *testing.T) string {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}

// The dev layout against a real tmux on a private socket (never the
// user's server).
func TestTmuxLayoutLive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no tmux on Windows")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sock := fmt.Sprintf("karya-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	old := tmuxBin
	tmuxBin = []string{"tmux", "-L", sock, "-f", os.DevNull}
	t.Cleanup(func() {
		exec.Command("tmux", "-L", sock, "kill-server").Run()
		tmuxBin = old
	})
	t.Setenv("TMUX", "")
	dir := t.TempDir()
	sleep := []string{"sleep", "30"}
	plan := tmuxPlan("kt", dir, sleep, []string{"KARYA_WORKTREE=" + dir}, &devServer{Watch: sleep, Start: sleep}, false)
	if err := runTmux("kt", plan, false); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("tmux", "-L", sock, "list-panes", "-t", "kt:", "-F", "#{pane_active} #{pane_left} #{pane_top}").Output()
	if err != nil {
		t.Fatal(err)
	}
	panes := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(panes) != 3 || !strings.HasPrefix(panes[0], "1 0 0") {
		t.Fatalf("want 3 panes, karya's (top-left) active: %q", panes)
	}
	env, _ := exec.Command("tmux", "-L", sock, "show-environment", "-t", "kt", "KARYA_WORKTREE").Output()
	if !strings.Contains(string(env), dir) {
		t.Fatalf("session env %q", env)
	}
	// A second launch attaches to the existing session, layout untouched.
	if err := runTmux("kt", plan, false); err != nil {
		t.Fatal(err)
	}
	out, _ = exec.Command("tmux", "-L", sock, "list-panes", "-t", "kt:").Output()
	if n := len(strings.Split(strings.TrimSpace(string(out)), "\n")); n != 3 {
		t.Fatalf("relaunch rebuilt the layout: %d panes", n)
	}
}
