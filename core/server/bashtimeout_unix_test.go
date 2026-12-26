//go:build !windows

package server

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// A timeout stops what the command started, not only the shell.
func TestBashTimeoutStopsTheProcessTree(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	res, err := bashOf(t).Execute(map[string]any{"command": "sh -c 'sleep 30 & echo $! > " + pidfile + "; wait'", "timeout": float64(1000)},
		&tn.ToolContext{Ctx: context.Background()})
	if err != nil || !res.IsError {
		t.Fatalf("res = %+v, %v", res, err)
	}
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	for end := time.Now().Add(3 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("the grandchild outlived the timeout")
		}
	}
}
