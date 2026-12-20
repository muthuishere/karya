//go:build windows

package tui

import (
	"errors"
	"os"
)

// FindProcess succeeding on Windows means the process exists.
func signalZero(*os.Process) bool { return true }

func runTmux(string, [][]string, bool) error {
	return errors.New("--tmux is not supported on Windows")
}

func killTmuxSession(string) {}
