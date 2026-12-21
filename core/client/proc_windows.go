//go:build windows

package client

import (
	"os/exec"
	"path/filepath"
	"syscall"
)

const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200
)

// Detach makes cmd outlive this process and its terminal. It gets a console of
// its own that nobody sees, which the commands it runs share. With no console
// (DETACHED_PROCESS) Windows opened one, a Terminal window on Windows 11, for
// every command.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | createNewProcessGroup}
}

func sibling(exe, name string) string { return filepath.Join(filepath.Dir(exe), name+".exe") }
