//go:build windows

package providers

import (
	"os/exec"
	"syscall"
)

func setProcGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func killProcGroup(c *exec.Cmd) {
	if c.Process != nil {
		c.Process.Kill()
	}
}
