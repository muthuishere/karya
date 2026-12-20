package tui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/worktree"
	"github.com/muthuishere/karya/term/internal/ui"
)

// adoptEnv marks the karya started inside the --tmux session: it runs in
// an already-created worktree and owns its exit cleanup.
const adoptEnv = "KARYA_WORKTREE"

// reapAfter is how long an unused, clean worktree is kept.
const reapAfter = 7 * 24 * time.Hour

type wtFlags struct {
	on   bool   // --worktree given
	name string // its optional value ("" = generated)
	tmux bool   // --tmux
}

// splitWorktreeFlags takes --worktree [name] (or --worktree=name) and
// --tmux out of args: the flag package cannot express an optional value.
// The value is the next argument unless that starts with "-".
func splitWorktreeFlags(args []string) ([]string, wtFlags) {
	var f wtFlags
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		switch {
		case a == "--worktree" || a == "-worktree":
			f.on = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				f.name = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--worktree=") || strings.HasPrefix(a, "-worktree="):
			f.on = true
			_, f.name, _ = strings.Cut(a, "=")
		case a == "--tmux" || a == "-tmux":
			f.tmux = true
		default:
			out = append(out, a)
		}
	}
	return out, f
}

// checkTmux validates --tmux before anything is created.
func checkTmux(f wtFlags) error {
	if !f.tmux {
		return nil
	}
	if !f.on {
		return errors.New("--tmux needs --worktree")
	}
	if runtime.GOOS == "windows" {
		return errors.New("--tmux is not supported on Windows")
	}
	if _, err := exec.LookPath(tmuxBin[0]); err != nil {
		return errors.New("--tmux needs tmux installed (not found on PATH)")
	}
	return nil
}

// setupWorktree resolves which worktree (if any) this session runs in and
// chdirs into it: a --resume of a session bound to a worktree goes back to
// it (or aborts with worktree_gone), the karya inside a --tmux session
// adopts the worktree its parent made, and --worktree creates one.
func setupWorktree(ctx context.Context, f wtFlags, wd, resume string) (*worktree.Worktree, error) {
	var w *worktree.Worktree
	if resume != "" {
		got, err := worktree.CheckResume(resume)
		if err != nil {
			return nil, err
		}
		w = got
	}
	if p := os.Getenv(adoptEnv); w == nil && p != "" {
		os.Unsetenv(adoptEnv) // children (the server, tools) are not adopters
		if got, ok := worktree.Lookup(p); ok {
			w = got
		}
	}
	if w == nil && f.on {
		_, _ = worktree.Reap(ctx, reapAfter, serverLive)
		got, err := worktree.Create(ctx, wd, f.name)
		if err != nil {
			return nil, err
		}
		w = got
		fmt.Fprintf(os.Stderr, "karya: worktree %s (branch %s) at %s\n", w.Name, orDash(w.Branch), w.Path)
	}
	if w == nil {
		return nil, nil
	}
	if err := os.Chdir(w.Path); err != nil {
		return nil, err
	}
	_ = worktree.Bind(w.Path, "")
	return w, nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func uiWorktree(w *worktree.Worktree) *ui.WorktreeInfo {
	if w == nil {
		return nil
	}
	return &ui.WorktreeInfo{Name: w.Name, Path: w.Path, Branch: w.Branch}
}

// finishWorktree runs when the session ends: back to the launch directory
// (home if it vanished), then remove the worktree if nothing would be lost,
// keep it if it has commits, and ask when it has uncommitted changes
// (keep, unless the answer is yes; keep without asking when not
// interactive).
func finishWorktree(ctx context.Context, w *worktree.Worktree, orig string, in io.Reader, out io.Writer, interactive bool) (removed bool) {
	if err := os.Chdir(orig); err != nil {
		if home, herr := os.UserHomeDir(); herr == nil {
			_ = os.Chdir(home)
		}
	}
	ch, err := w.Check(ctx)
	switch {
	case err != nil:
		fmt.Fprintf(out, "karya: kept worktree %s (could not check it: %v)\n", w.Path, err)
		return false
	case !ch.Lost():
		stopServer(w.Path)
		if err := w.Remove(ctx, false); err != nil {
			fmt.Fprintf(out, "karya: kept worktree %s: %v\n", w.Path, err)
			return false
		}
		fmt.Fprintf(out, "karya: removed worktree %s (no changes)\n", w.Path)
		return true
	case !ch.Dirty:
		fmt.Fprintf(out, "karya: kept worktree %s (branch %s has %d new commit(s))\n", w.Path, orDash(w.Branch), ch.Commits)
		return false
	}
	if !interactive {
		fmt.Fprintf(out, "karya: kept worktree %s (uncommitted changes)\n", w.Path)
		return false
	}
	fmt.Fprintf(out, "Worktree %s has uncommitted changes. Remove it and discard them? [y/N] ", w.Path)
	ans, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
		fmt.Fprintf(out, "karya: kept worktree %s\n", w.Path)
		return false
	}
	stopServer(w.Path)
	if err := w.Remove(ctx, true); err != nil {
		fmt.Fprintf(out, "karya: kept worktree %s: %v\n", w.Path, err)
		return false
	}
	fmt.Fprintf(out, "karya: removed worktree %s\n", w.Path)
	return true
}

// serverLive reports whether a server still runs for dir (its worktree is
// in use and must not be reaped).
func serverLive(dir string) bool {
	info, _, err := portfile.Read(dir)
	if err != nil {
		return false
	}
	p, err := os.FindProcess(info.PID)
	return err == nil && signalZero(p)
}

// stopServer asks the worktree's own server to exit before its folder is
// removed, and waits briefly for its port file to go.
func stopServer(dir string) {
	info, _, err := portfile.Read(dir)
	if err != nil || info.PID == os.Getpid() || info.PID <= 0 {
		return
	}
	p, err := os.FindProcess(info.PID)
	if err != nil || p.Signal(os.Interrupt) != nil {
		return
	}
	for i := 0; i < 30; i++ {
		if _, _, err := portfile.Read(dir); err != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// isTerminal reports whether f is a character device (a prompt can be
// answered).
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// launchTmux opens the worktree session in tmux running this karya again
// (args minus --worktree/--tmux) in the worktree; that karya adopts the
// worktree through KARYA_WORKTREE and does the exit cleanup.
func launchTmux(w *worktree.Worktree, args []string) int {
	exe, err := os.Executable()
	if err != nil {
		exe = "karya"
	}
	var dev *devServer
	if d, ok := detectDev(w.Path); ok {
		dev = &d
	}
	name := tmuxSessionName(w.Path)
	plan := tmuxPlan(name, w.Path, append([]string{exe}, args...), []string{adoptEnv + "=" + w.Path}, dev, os.Getenv("TMUX") != "")
	if err := runTmux(name, plan, true); err != nil {
		fmt.Fprintln(os.Stderr, "karya:", err)
		return 1
	}
	return 0
}

// tmuxSessionName is the worktree's directory name, made safe for tmux
// (no '.' or ':').
func tmuxSessionName(path string) string {
	return strings.NewReplacer(".", "_", ":", "_").Replace(filepath.Base(path))
}
