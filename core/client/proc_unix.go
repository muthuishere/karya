//go:build !windows

package client

import (
	"os/exec"
	"path/filepath"
	"syscall"
)

func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func sibling(exe, name string) string { return filepath.Join(filepath.Dir(exe), name) }
