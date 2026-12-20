//go:build windows

package browser

import (
	"os/exec"
	"syscall"
)

func setGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func killGroup(c *exec.Cmd) { c.Process.Kill() }
