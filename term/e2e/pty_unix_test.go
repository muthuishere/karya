//go:build !windows

package e2e

import (
	"io"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ptyProc is a program under a pseudo-terminal of 40 rows and 120 columns.
type ptyProc struct {
	done chan struct{} // closed when it has exited
	keys io.Writer     // its keyboard
	kill func()        // ends it, if it still runs, and waits
	// hangup closes the terminal under the program, as closing its window does.
	hangup func()
	resize func(cols, rows int) // nil where the harness cannot
	term   *termScreen          // what it shows
}

// startPTY runs argv under script(1), which keeps the terminal open.
func startPTY(t *testing.T, dir string, env []string, argv ...string) *ptyProc {
	t.Helper()
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("script(1) is needed for a pseudo-terminal")
	}
	inner := "stty rows 40 cols 120; exec " + strings.Join(argv, " ")
	cmd := exec.Command("script", "-qfec", inner, "/dev/null")
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("script", "-q", "/dev/null", "sh", "-c", inner)
	}
	cmd.Dir, cmd.Env = dir, env
	stdin, _ := cmd.StdinPipe() // held open: the terminal never sees EOF
	term := newTermScreen(t, 120, 40)
	cmd.Stdout = term
	cmd.WaitDelay = 2 * time.Second // a process left behind may hold the output open
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &ptyProc{done: make(chan struct{}), keys: stdin, term: term}
	go func() { cmd.Wait(); close(p.done) }()
	p.kill = func() {
		stdin.Close()
		cmd.Process.Kill()
		<-p.done
	}
	p.hangup = p.kill // script(1) holds the terminal
	return p
}

// sleep3 is a shell command of about 3 seconds.
const sleep3 = "sleep 3"

// shortTemp is where a HOME goes: a unix socket path must fit in about 100 bytes.
const shortTemp = "/tmp"

func pidAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
func endPID(pid int)        { syscall.Kill(pid, syscall.SIGTERM) }
func killPID(pid int)       { syscall.Kill(pid, syscall.SIGKILL) }
