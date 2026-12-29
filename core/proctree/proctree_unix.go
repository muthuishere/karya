//go:build !windows

// Package proctree ties an agent's whole process tree to Karya: npx and other
// launchers start the real agent as a child, which must not outlive the agent,
// the session or a killed server.
package proctree

import (
	"os/exec"
	"syscall"
)

// guard leaves a watcher in the agent's process group, then becomes the agent.
// The watcher kills the group when Karya ($PPID) ends, however it ends (a
// zombie has ended: a released server is not always reaped), or when the agent
// itself has ended while something it started lives on. It does nothing unless the agent leads its group.
const guard = `k=$PPID
alive() {
	kill -0 $1 || return 1
	s=
	if [ -r /proc/$1/stat ]; then read -r _ _ s _ </proc/$1/stat; else s=$(ps -o state= -p $1); fi
	case $s in Z*) return 1 ;; esac
}
(
	while alive $k && alive $$; do sleep 1; done
	kill -9 -$$
) </dev/null >/dev/null 2>&1 &
exec "$@"`

// Guard is argv such that the process group it leads dies with this process.
// The caller must start it as a group leader (toolnexus and Start do).
func Guard(argv []string) []string {
	if _, err := exec.LookPath(argv[0]); err != nil {
		return argv // let the start fail with its usual error
	}
	return append([]string{"/bin/sh", "-c", guard, "sh"}, argv...)
}

// Start starts cmd so that kill ends it and everything it started. A context
// that cancels cmd does the same.
func Start(cmd *exec.Cmd) (kill func(), err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill = func() {
		if cmd.Process != nil {
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	if cmd.Cancel != nil {
		cmd.Cancel = func() error { kill(); return nil }
	}
	return kill, cmd.Start()
}
