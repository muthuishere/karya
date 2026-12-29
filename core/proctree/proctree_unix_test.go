//go:build !windows

package proctree

import (
	"bufio"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// An agent that ends while its child still holds its output takes the child
// with it, even before anyone reaps the agent (it is a zombie until then).
func TestGuardEndsTheTreeOfAnAgentThatCrashed(t *testing.T) {
	argv := Guard([]string{"/bin/sh", "-c", "sleep 60 & echo $!; exit 3"})
	cmd := exec.Command(argv[0], argv[1:]...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	kill, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { kill(); cmd.Wait() }()
	line, _ := bufio.NewReader(out).ReadString('\n')
	pid, _ := strconv.Atoi(strings.TrimSpace(line))
	if pid <= 0 {
		t.Fatalf("child pid %q", line)
	}
	for end := time.Now().Add(8 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("child %d outlived its crashed agent", pid)
		}
	}
}
