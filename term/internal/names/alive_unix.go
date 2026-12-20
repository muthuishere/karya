//go:build !windows

package names

import (
	"errors"
	"os"
	"syscall"
)

// processAlive: signal 0 reaches it (EPERM still means it exists).
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}
