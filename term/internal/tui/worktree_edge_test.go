package tui

import (
	"bytes"
	"context"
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

func TestSplitWorktreeFlagsEdgeCases(t *testing.T) {
	for _, c := range []struct {
		in   []string
		rest []string
		want wtFlags
	}{
		{nil, []string{}, wtFlags{}},
		{[]string{"--worktree="}, []string{}, wtFlags{on: true}},
		{[]string{"--worktree=a=b"}, []string{}, wtFlags{on: true, name: "a=b"}},
		{[]string{"--worktree", "-"}, []string{"-"}, wtFlags{on: true}},
		{[]string{"--worktree", "#12", "prompt text"}, []string{"prompt text"}, wtFlags{on: true, name: "#12"}},
		{[]string{"-tmux", "--worktree"}, []string{}, wtFlags{on: true, tmux: true}},
		{[]string{"--worktree", "a", "--worktree", "b"}, []string{}, wtFlags{on: true, name: "b"}},
		{[]string{"--worktreeX"}, []string{"--worktreeX"}, wtFlags{}},
		{[]string{"--", "--tmux"}, []string{"--", "--tmux"}, wtFlags{}},
		{[]string{"--worktree", "--"}, []string{"--"}, wtFlags{on: true}},
	} {
		rest, f := splitWorktreeFlags(c.in)
		if !reflect.DeepEqual(rest, c.rest) || f != c.want {
			t.Errorf("%q → %q %+v; want %q %+v", c.in, rest, f, c.rest, c.want)
		}
	}
}

func TestDetectDevLockfilesAndBadJSON(t *testing.T) {
	for _, c := range []struct {
		locks []string
		pm    string
	}{
		{nil, "npm"},
		{[]string{"yarn.lock"}, "yarn"},
		{[]string{"bun.lock"}, "bun"},
		{[]string{"yarn.lock", "bun.lockb"}, "bun"},
		{[]string{"pnpm-lock.yaml", "yarn.lock"}, "pnpm"},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"dev":"vite","start":"node .","watch":"w","dev:watch":"dw"}}`), 0o644)
		for _, l := range c.locks {
			os.WriteFile(filepath.Join(dir, l), nil, 0o644)
		}
		d, ok := detectDev(dir)
		if !ok || !reflect.DeepEqual(d.Start, []string{c.pm, "run", "dev"}) || !reflect.DeepEqual(d.Watch, []string{c.pm, "run", "watch"}) {
			t.Errorf("locks %v: %+v", c.locks, d)
		}
	}
	dir := t.TempDir()
	for _, body := range []string{`{bad`, `[]`, `{"scripts":null}`, `{"scripts":{"dev":""}}`} {
		os.WriteFile(filepath.Join(dir, "package.json"), []byte(body), 0o644)
		if _, ok := detectDev(dir); ok {
			t.Errorf("%s detected as a dev project", body)
		}
	}
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"watch":"tsc -w"}}`), 0o644)
	if d, ok := detectDev(dir); !ok || d.Start != nil || d.Watch == nil {
		t.Errorf("watch only: %+v %v", d, ok)
	}
}

func TestTmuxPlanEnvAndWatchOnly(t *testing.T) {
	plain := tmuxPlan("s", "/w", []string{"karya", "-x"}, []string{"A=1", "B=2"}, nil, false)
	want := [][]string{{"new-session", "-A", "-s", "s", "-c", "/w", "-e", "A=1", "-e", "B=2", "--", "karya", "-x"}}
	if !reflect.DeepEqual(plain, want) {
		t.Fatalf("plain: %q", plain)
	}
	in := tmuxPlan("s", "/w", []string{"karya"}, nil, nil, true)
	if len(in) != 2 || in[0][1] != "-d" || in[1][0] != "switch-client" {
		t.Fatalf("plain inside tmux: %q", in)
	}
	watch := tmuxPlan("s", "/w", []string{"karya"}, nil, &devServer{Watch: []string{"npm", "run", "watch"}}, false)
	if len(watch) != 4 || watch[1][0] != "split-window" || watch[1][1] != "-h" || watch[2][0] != "select-pane" {
		t.Fatalf("watch only: %q", watch)
	}
}

func TestTmuxSessionNameEdgeCases(t *testing.T) {
	for in, want := range map[string]string{
		"/a/b/plain":      "plain",
		"/a/x:y.z":        "x_y_z",
		"rel/dir.wt":      "dir_wt",
		"/a/trailing/":    "trailing",
		"/a/proj-wt-pr-3": "proj-wt-pr-3",
	} {
		if got := tmuxSessionName(filepath.FromSlash(in)); got != want {
			t.Errorf("tmuxSessionName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOrDash(t *testing.T) {
	if orDash("") != "-" || orDash("x") != "x" {
		t.Fatal("orDash")
	}
	if uiWorktree(nil) != nil {
		t.Fatal("nil worktree")
	}
	u := uiWorktree(&worktree.Worktree{Name: "n", Path: "/p", Branch: "b"})
	if u.Name != "n" || u.Path != "/p" || u.Branch != "b" {
		t.Fatalf("%+v", u)
	}
}

// A plain (no dev scripts) session on a private tmux socket: created
// detached, reused on relaunch, killed by killTmuxSession.
func TestTmuxPlainLive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no tmux on Windows")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sock := fmt.Sprintf("karya-edge-%d-%d", os.Getpid(), time.Now().UnixNano())
	old := tmuxBin
	tmuxBin = []string{"tmux", "-L", sock, "-f", os.DevNull}
	t.Cleanup(func() {
		exec.Command("tmux", "-L", sock, "kill-server").Run()
		tmuxBin = old
	})
	t.Setenv("TMUX", "")
	dir := t.TempDir()
	plan := tmuxPlan("plain_s", dir, []string{"sleep", "30"}, []string{"KARYA_WORKTREE=" + dir}, nil, false)
	if err := runTmux("plain_s", plan, false); err != nil {
		t.Fatal(err)
	}
	has := func() bool { return exec.Command("tmux", "-L", sock, "has-session", "-t", "=plain_s").Run() == nil }
	if !has() {
		t.Fatal("session not created")
	}
	if err := runTmux("plain_s", plan, false); err != nil {
		t.Fatal("relaunch:", err)
	}
	out, _ := exec.Command("tmux", "-L", sock, "list-sessions", "-F", "#{session_name}").Output()
	if n := strings.Count(string(out), "plain_s"); n != 1 {
		t.Fatalf("sessions: %q", out)
	}
	// "=" makes the target exact: a session whose name starts the same is
	// not touched by killing another.
	other := tmuxPlan("plain_s_more", dir, []string{"sleep", "30"}, nil, nil, false)
	runTmux("plain_s_more", other, false)
	killTmuxSession("plain_s")
	if has() {
		t.Fatal("killTmuxSession left the session")
	}
	if exec.Command("tmux", "-L", sock, "has-session", "-t", "=plain_s_more").Run() != nil {
		t.Fatal("killing one session took a prefix-sharing one with it")
	}
	// A failing intermediate command is reported.
	bad := [][]string{{"no-such-tmux-command"}, {"attach-session", "-t", "x"}}
	if err := runTmux("fresh_name", bad, false); err == nil || !strings.Contains(err.Error(), "no-such-tmux-command") {
		t.Fatalf("bad plan: %v", err)
	}
}

func TestFinishWorktreeKeepsWhenCheckFails(t *testing.T) {
	orig := mustWd(t)
	defer os.Chdir(orig)
	notGit := t.TempDir()
	w := &worktree.Worktree{Name: "x", Path: notGit, Repo: notGit}
	var out bytes.Buffer
	if finishWorktree(context.Background(), w, orig, strings.NewReader("y\n"), &out, true) {
		t.Fatal("removed a worktree it could not check")
	}
	if !strings.Contains(out.String(), "could not check") {
		t.Fatalf("out: %s", out.String())
	}
	if _, err := os.Stat(notGit); err != nil {
		t.Fatal("directory gone")
	}
}

func TestFinishWorktreeAnswers(t *testing.T) {
	repo := gitRepo(t)
	orig := mustWd(t)
	defer os.Chdir(orig)
	ctx := context.Background()
	for _, c := range []struct {
		answer      string
		interactive bool
		removed     bool
	}{
		{"n\n", true, false},
		{"\n", true, false},
		{"", true, false}, // EOF
		{"YES\n", false, false},
		{" Yes \n", true, true},
	} {
		w, err := worktree.Create(ctx, repo, "ans")
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(w.Path, "dirty.txt"), []byte("x"), 0o644)
		var out bytes.Buffer
		got := finishWorktree(ctx, w, orig, strings.NewReader(c.answer), &out, c.interactive)
		if got != c.removed {
			t.Errorf("answer %q interactive=%v: removed=%v\n%s", c.answer, c.interactive, got, out.String())
		}
		if _, err := os.Stat(w.Path); (err == nil) == c.removed {
			t.Errorf("answer %q: directory state wrong", c.answer)
		}
		if !c.removed {
			w.Remove(ctx, true)
		}
	}
}

func TestFinishWorktreeChdirFallsBackHome(t *testing.T) {
	repo := gitRepo(t)
	orig := mustWd(t)
	defer os.Chdir(orig)
	home := t.TempDir()
	t.Setenv("HOME", home)
	w, err := worktree.Create(context.Background(), repo, "home")
	if err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "vanished")
	var out bytes.Buffer
	if !finishWorktree(context.Background(), w, gone, nil, &out, false) {
		t.Fatalf("clean worktree not removed: %s", out.String())
	}
	wd, _ := os.Getwd()
	if r, _ := filepath.EvalSymlinks(home); wd != r && wd != home {
		t.Fatalf("cwd %s, want home %s", wd, home)
	}
}
