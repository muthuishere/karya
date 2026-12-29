//go:build windows

// Package proctree ties an agent's whole process tree to Karya: npx and other
// launchers start the real agent as a child, which must not outlive the agent,
// the session or a killed server.
package proctree

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Guard is argv unchanged: on Windows a job object does the tying, and
// toolnexus already puts its ACP agents in one.
func Guard(argv []string) []string { return argv }

// Start starts cmd in a job object that is closed by kill, by a context that
// cancels cmd, or by this process ending.
func Start(cmd *exec.Cmd) (kill func(), err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	job, jerr := windows.CreateJobObject(nil, nil)
	if jerr == nil {
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, jerr = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	}
	var once sync.Once
	kill = func() {
		once.Do(func() {
			if job != 0 {
				windows.CloseHandle(job)
			}
			if cmd.Process != nil {
				cmd.Process.Kill()
			}
		})
	}
	if cmd.Cancel != nil {
		cmd.Cancel = func() error { kill(); return nil }
	}
	if err := cmd.Start(); err != nil {
		kill()
		return kill, err
	}
	if jerr == nil { // without a job, only the launcher can be killed
		if p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
			windows.AssignProcessToJobObject(job, p)
			windows.CloseHandle(p)
		}
	}
	return kill, nil
}
