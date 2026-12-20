//go:build !windows

package lsp

import (
	"os/exec"
	"syscall"
)

// setProcGroup puts the server in its own group so gopls's `go` children
// die with it.
func setProcGroup(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killProcGroup(c *exec.Cmd) {
	if c.Process != nil {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}
