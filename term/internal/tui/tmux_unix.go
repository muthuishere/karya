//go:build !windows

package tui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func signalZero(p *os.Process) bool { return p.Signal(syscall.Signal(0)) == nil }

// runTmux runs plan with tmuxBin. Every command but the last runs quietly;
// the last (attach / switch / new-session -A) gets the terminal when
// attach is true and is skipped otherwise (tests). An existing session of
// the same name is attached to as is, its layout untouched.
func runTmux(name string, plan [][]string, attach bool) error {
	tmux := func(args ...string) *exec.Cmd {
		return exec.Command(tmuxBin[0], append(append([]string{}, tmuxBin[1:]...), args...)...)
	}
	last := plan[len(plan)-1]
	if tmux("has-session", "-t", "="+name).Run() == nil {
		if !attach {
			return nil // nothing to create, and attaching is skipped (new-session -A -d would still attach)
		}
		if last[0] == "new-session" { // plain plan: -A attaches
			plan = plan[len(plan)-1:]
		} else {
			plan = [][]string{last}
		}
	}
	for i, args := range plan {
		if i == len(plan)-1 {
			if !attach {
				if args[0] == "new-session" {
					args = append([]string{"new-session", "-d"}, args[1:]...)
				} else {
					return nil
				}
			}
			cmd := tmux(args...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					return fmt.Errorf("tmux %s exited %d", args[0], ee.ExitCode())
				}
				return err
			}
			return nil
		}
		if out, err := tmux(args...).CombinedOutput(); err != nil {
			return fmt.Errorf("tmux %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// killTmuxSession ends the worktree's tmux session (its dev-server panes)
// once the worktree is gone.
func killTmuxSession(name string) {
	_ = exec.Command(tmuxBin[0], append(append([]string{}, tmuxBin[1:]...), "kill-session", "-t", "="+name)...).Run()
}
