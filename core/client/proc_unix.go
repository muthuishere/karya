//go:build !windows

package client

import (
	"os/exec"
	"path/filepath"
	"syscall"
)

// Detach makes cmd outlive this process and its terminal.
func Detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func sibling(exe, name string) string { return filepath.Join(filepath.Dir(exe), name) }
