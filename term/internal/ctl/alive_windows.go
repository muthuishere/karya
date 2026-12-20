//go:build windows

package ctl

import "os"

func alive(pid int) bool {
	p, err := os.FindProcess(pid) // opens the process: fails when it is gone
	if err != nil {
		return false
	}
	p.Release()
	return true
}
